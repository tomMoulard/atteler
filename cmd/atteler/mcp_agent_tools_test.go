package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tommoulard/atteler/pkg/agent"
	"github.com/tommoulard/atteler/pkg/autonomy"
	appconfig "github.com/tommoulard/atteler/pkg/config"
	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/mcp"
	"github.com/tommoulard/atteler/pkg/mcp/mcptest"
	"github.com/tommoulard/atteler/pkg/mcpbridge"
	attshell "github.com/tommoulard/atteler/pkg/shell"
)

const agentMCPHelperEnv = "GO_WANT_ATTELER_AGENT_MCP_HELPER_PROCESS"

// TestAgentMCPHelperProcess is the fake MCP server process for the agent-loop
// wiring tests. It only runs when a test re-executes the test binary.
//
//nolint:paralleltest // Helper process entry point.
func TestAgentMCPHelperProcess(_ *testing.T) {
	if os.Getenv(agentMCPHelperEnv) != "1" {
		return
	}

	err := mcptest.Serve(os.Stdin, os.Stdout, []mcptest.Tool{
		{
			Definition: mcp.Tool{
				Name:        "search",
				Description: "Search issues.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`),
				Annotations: map[string]any{"readOnlyHint": true},
			},
			Handler: func(args map[string]any) map[string]any {
				return mcptest.TextResult(fmt.Sprintf("2 issues match %v", args["query"]), false)
			},
		},
		{
			Definition: mcp.Tool{
				Name:        "create_issue",
				Description: "Create an issue.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`),
			},
			Handler: func(args map[string]any) map[string]any {
				return mcptest.TextResult(fmt.Sprintf("created %v", args["title"]), false)
			},
		},
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	os.Exit(0)
}

func agentMCPTestConfig(t *testing.T) appconfig.Config {
	t.Helper()

	return appconfig.Config{MCP: appconfig.MCPConfig{Servers: map[string]appconfig.MCPServerConfig{
		"tracker": {
			Command: os.Args[0],
			Args:    []string{"-test.run=^TestAgentMCPHelperProcess$"},
			Env:     map[string]string{agentMCPHelperEnv: "1"},
			CWD:     t.TempDir(),
		},
		"disabled": {Command: "/nonexistent/never-started", Disabled: true},
	}}}
}

func newAgentMCPTestBridge(t *testing.T, cfg appconfig.Config, level autonomy.Level) *mcpbridge.Bridge {
	t.Helper()

	bridge := newMCPToolBridge(cfg, level)

	t.Cleanup(func() { closeMCPToolBridge(context.WithoutCancel(t.Context()), bridge) })

	return bridge
}

func toolNames(tools []llm.ToolDefinition) []string {
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}

	return names
}

func TestNewMCPToolBridge_NilWithoutEnabledServers(t *testing.T) {
	t.Parallel()

	assert.Nil(t, newMCPToolBridge(appconfig.Config{}, autonomy.Medium))
	assert.Nil(t, newMCPToolBridge(appconfig.Config{MCP: appconfig.MCPConfig{Servers: map[string]appconfig.MCPServerConfig{
		"off": {Command: "off-mcp", Disabled: true},
	}}}, autonomy.Medium))
}

func TestMCPToolsForAgent_FiltersByAgentGrantsAndAutonomy(t *testing.T) {
	t.Parallel()

	bridge := newAgentMCPTestBridge(t, agentMCPTestConfig(t), autonomy.Medium)

	var warnings bytes.Buffer

	assert.Empty(t, mcpToolsForAgent(t.Context(), bridge, autonomy.Low, agentSelection{}, &warnings), "low autonomy advertises no MCP tool")

	all := mcpToolsForAgent(t.Context(), bridge, autonomy.Medium, agentSelection{}, &warnings)
	assert.ElementsMatch(t, []string{"mcp__tracker__search", "mcp__tracker__create_issue"}, toolNames(all))
	assert.Empty(t, warnings.String())

	readOnly := agentSelection{ok: true, agent: agent.Agent{
		Name:            "reader",
		ToolPermissions: map[string]bool{"read": true, "mcp__tracker__search": true},
	}}
	assert.Equal(t, []string{"mcp__tracker__search"}, toolNames(mcpToolsForAgent(t.Context(), bridge, autonomy.Medium, readOnly, &warnings)))

	noGrant := agentSelection{ok: true, agent: agent.Agent{Name: "plain", ToolPermissions: map[string]bool{"read": true}}}
	assert.Empty(t, mcpToolsForAgent(t.Context(), bridge, autonomy.Medium, noGrant, &warnings), "restricted agents get no MCP tool without a grant")
}

func TestMCPToolsForAgent_ReportsFailingServerOnWarnings(t *testing.T) {
	t.Parallel()

	bridge := newAgentMCPTestBridge(t, appconfig.Config{MCP: appconfig.MCPConfig{Servers: map[string]appconfig.MCPServerConfig{
		"broken": {Command: "/nonexistent/atteler-mcp-server"},
	}}}, autonomy.Medium)

	var warnings bytes.Buffer

	assert.Empty(t, mcpToolsForAgent(t.Context(), bridge, autonomy.Medium, agentSelection{}, &warnings))
	assert.Contains(t, warnings.String(), `warning: mcp server "broken"`)
}

func TestAgentToolPolicy_RestrictedAgentCannotCallUngrantedMCPTool(t *testing.T) {
	t.Parallel()

	bridge := newAgentMCPTestBridge(t, agentMCPTestConfig(t), autonomy.High)
	_, errs := bridge.Discover(t.Context())
	require.Empty(t, errs)

	restricted := agent.Agent{Name: "reader", ToolPermissions: map[string]bool{"mcp__tracker__search": true}}
	policy := agentToolPolicy(autonomy.High, bridge, restricted, true)

	decision := policy(t.Context(), llm.ToolCall{Name: "mcp__tracker__create_issue"}, llm.AgentLoopBudgetSnapshot{})
	assert.Equal(t, llm.ToolPolicyDeny, decision.Verdict)
	assert.Equal(t, "agent.tool.deny", decision.MatchedRule)

	decision = policy(t.Context(), llm.ToolCall{Name: "mcp__tracker__search"}, llm.AgentLoopBudgetSnapshot{})
	assert.Equal(t, llm.ToolPolicyAllow, decision.Verdict)
	assert.Equal(t, mcpbridge.RuleAllowAutonomy, decision.MatchedRule)
}

func TestCallLLMWithTools_ModelCallsConfiguredMCPTool(t *testing.T) {
	t.Parallel()

	bridge := newAgentMCPTestBridge(t, agentMCPTestConfig(t), autonomy.Medium)

	provider := &runOnceSequenceProvider{
		name:  "openai",
		model: "openai/gpt-test",
		responses: []*llm.Response{
			{
				Model:      "openai/gpt-test",
				StopReason: llm.StopToolUse,
				ToolCalls: []llm.ToolCall{{
					ID:    "call-1",
					Name:  "mcp__tracker__search",
					Input: map[string]any{"query": "login"},
				}},
			},
			{Model: "openai/gpt-test", Content: "two login issues", StopReason: llm.StopEndTurn},
		},
	}
	registry := llm.NewRegistry()
	registry.Register(provider)

	msg := callLLMWithTools(t.Context(), registry, llm.CompleteParams{
		Model:    "openai/gpt-test",
		Messages: []llm.Message{{Role: llm.RoleUser, Content: "how many login issues?"}},
	}, llmRequest{
		autonomy:   autonomy.Medium,
		mcpTools:   bridge,
		workingDir: t.TempDir(),
	}, newEventLineBuffer())

	require.NoError(t, msg.err)
	assert.Equal(t, "two login issues", msg.content)
	require.Len(t, provider.requests, 2)

	first := provider.requests[0]
	assert.Contains(t, toolNames(first.Tools), llm.ToolNameBash)
	assert.Contains(t, toolNames(first.Tools), "mcp__tracker__search")
	require.NotEmpty(t, first.Messages)
	assert.Contains(t, first.Messages[0].Content, "Tools named mcp__<server>__<tool> are provided by external MCP servers")

	assertToolResultFedBack(t, provider.requests[1], "call-1", "2 issues match login")
}

func TestRunOnceCompleteWithAutonomyTranscript_ModelCallsConfiguredMCPTool(t *testing.T) {
	t.Parallel()

	bridge := newAgentMCPTestBridge(t, agentMCPTestConfig(t), autonomy.High)
	tools := mcpToolsForAgent(t.Context(), bridge, autonomy.High, agentSelection{}, nil)
	require.NotEmpty(t, tools)

	provider := &runOnceSequenceProvider{
		name:  "openai",
		model: "openai/gpt-test",
		responses: []*llm.Response{
			{
				Model:      "openai/gpt-test",
				StopReason: llm.StopToolUse,
				ToolCalls: []llm.ToolCall{{
					ID:    "call-1",
					Name:  "mcp__tracker__create_issue",
					Input: map[string]any{"title": "flaky login"},
				}},
			},
			{Model: "openai/gpt-test", Content: "created it", StopReason: llm.StopEndTurn},
		},
	}
	registry := llm.NewRegistry()
	registry.Register(provider)

	resp, _, _, err := runOnceCompleteWithAutonomyTranscript(
		t.Context(),
		registry,
		llm.CompleteParams{
			Model:    "openai/gpt-test",
			Messages: []llm.Message{{Role: llm.RoleUser, Content: "file the bug"}},
			Tools:    append(llm.DefaultTools(), tools...),
		},
		nil,
		llm.AgentLoopBudget{MaxModelCalls: 3, MaxToolCalls: 2},
		autonomy.High,
		agent.Agent{},
		false,
		0,
		responseRecordOptions{},
		nil,
		false,
		"",
		nil,
		attshell.AuditContext{Caller: "test"},
		bridge,
	)
	require.NoError(t, err)
	assert.Equal(t, "created it", resp.Content)
	require.Len(t, provider.requests, 2)

	assertToolResultFedBack(t, provider.requests[1], "call-1", "created flaky login")
}

func assertToolResultFedBack(t *testing.T, params llm.CompleteParams, callID, content string) {
	t.Helper()

	for _, message := range params.Messages {
		if message.ToolResult != nil && message.ToolResult.ToolCallID == callID {
			assert.Equal(t, content, strings.TrimSpace(message.ToolResult.Content))
			assert.False(t, message.ToolResult.IsError)

			return
		}
	}

	require.Failf(t, "tool result not fed back", "no tool result for %s in %d messages", callID, len(params.Messages))
}
