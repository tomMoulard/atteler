package mcpbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tommoulard/atteler/pkg/autonomy"
	appconfig "github.com/tommoulard/atteler/pkg/config"
	"github.com/tommoulard/atteler/pkg/events"
	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/mcp"
	"github.com/tommoulard/atteler/pkg/mcp/mcptest"
)

const helperEnv = "GO_WANT_MCPBRIDGE_HELPER_PROCESS"

// TestMCPBridgeHelperProcess is the fake MCP server process. It only runs when
// a test re-executes the test binary with helperEnv set.
//
//nolint:paralleltest // Helper process entry point.
func TestMCPBridgeHelperProcess(_ *testing.T) {
	if os.Getenv(helperEnv) != "1" {
		return
	}

	if err := mcptest.Serve(os.Stdin, os.Stdout, fixtureTools()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	os.Exit(0)
}

func fixtureTools() []mcptest.Tool {
	return []mcptest.Tool{
		{
			Definition: mcp.Tool{
				Name:        "search",
				Title:       "Search issues",
				Description: "Search the issue tracker.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Search terms"},"state":{"type":"string","enum":["open","closed"]}},"required":["query"]}`),
				Annotations: map[string]any{"readOnlyHint": true},
			},
			Handler: func(args map[string]any) map[string]any {
				return mcptest.TextResult(fmt.Sprintf("found 2 issues for %v", args["query"]), false)
			},
		},
		{
			Definition: mcp.Tool{
				Name:        "create.issue",
				Description: "Create an issue.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"title":{"type":"string"}},"required":["title"]}`),
				Annotations: map[string]any{"destructiveHint": true},
			},
			Handler: func(args map[string]any) map[string]any {
				return map[string]any{
					"content":           []any{},
					"structuredContent": map[string]any{"id": 42, "title": args["title"]},
				}
			},
		},
		{
			Definition: mcp.Tool{
				Name:        "explode",
				InputSchema: json.RawMessage(`{"type":"object"}`),
			},
			Handler: func(map[string]any) map[string]any {
				return mcptest.TextResult("backend unavailable", true)
			},
		},
	}
}

func helperServer(t *testing.T) mcp.Server {
	t.Helper()

	return mcp.Server{
		Name:    "tracker",
		Command: os.Args[0],
		Args:    []string{"-test.run=^TestMCPBridgeHelperProcess$"},
		Env:     map[string]string{helperEnv: "1"},
		CWD:     t.TempDir(),
	}
}

func newTestBridge(t *testing.T, servers ...mcp.Server) *Bridge {
	t.Helper()

	bridge := New(servers, mcp.SessionOptions{})

	t.Cleanup(func() {
		assert.NoError(t, bridge.Close(context.WithoutCancel(t.Context())))
	})

	return bridge
}

func TestNew_NoServersReturnsNilBridge(t *testing.T) {
	t.Parallel()

	bridge := New(nil, mcp.SessionOptions{})
	require.Nil(t, bridge)

	defs, errs := bridge.Discover(t.Context())
	assert.Nil(t, defs)
	assert.Nil(t, errs)
	assert.False(t, bridge.Handles("mcp__x__y"))
	require.NoError(t, bridge.Close(t.Context()))

	next := func(context.Context, llm.ToolCall) llm.ToolResult { return llm.ToolResult{Content: "next"} }
	assert.Equal(t, "next", bridge.WrapExecutor(next)(t.Context(), llm.ToolCall{Name: "bash"}).Content)
}

func TestServersFromConfig_SkipsDisabledAndSortsByName(t *testing.T) {
	t.Parallel()

	servers := ServersFromConfig(appconfig.MCPConfig{Servers: map[string]appconfig.MCPServerConfig{
		"zeta":   {Command: "zeta-mcp", Args: []string{"--stdio"}, Env: map[string]string{"TOKEN": "x"}, CWD: "/tmp"},
		"alpha":  {Command: " alpha-mcp "},
		"off":    {Command: "off-mcp", Disabled: true},
		"broken": {},
	}})

	require.Len(t, servers, 2)
	assert.Equal(t, mcp.Server{Name: "alpha", Command: "alpha-mcp"}, servers[0])
	assert.Equal(t, mcp.Server{
		Name:    "zeta",
		Command: "zeta-mcp",
		Args:    []string{"--stdio"},
		Env:     map[string]string{"TOKEN": "x"},
		CWD:     "/tmp",
	}, servers[1])
}

func TestToolName_NamespacesAndSanitizes(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "mcp__github__create_issue", ToolName("github", "create_issue"))
	assert.Equal(t, "mcp__my_server__create_issue", ToolName("my server", "create.issue"))
	assert.Equal(t, "mcp______", ToolName("", ""), "empty parts become a single underscore")

	long := ToolName(strings.Repeat("s", 40), strings.Repeat("t", 40))
	assert.Len(t, long, maxToolNameLength)
	assert.True(t, strings.HasPrefix(long, ToolNamePrefix))
	assert.NotEqual(t, long, ToolName(strings.Repeat("s", 40), strings.Repeat("t", 41)), "hash suffix keeps truncated names distinct")
	assert.Equal(t, long, ToolName(strings.Repeat("s", 40), strings.Repeat("t", 40)), "names are stable")

	assert.True(t, IsToolName(" mcp__a__b"))
	assert.False(t, IsToolName("bash"))
}

func TestToolParameters_PreservesSchemaAndFillsObjectShape(t *testing.T) {
	t.Parallel()

	params, err := toolParameters(json.RawMessage(`{"type":"object","properties":{"q":{"type":"string","enum":["a","b"]}},"required":["q"],"additionalProperties":false}`))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{
		"type":                 "object",
		"properties":           map[string]any{"q": map[string]any{"type": "string", "enum": []any{"a", "b"}}},
		"required":             []any{"q"},
		"additionalProperties": false,
	}, params)

	params, err = toolParameters(json.RawMessage(`{}`))
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"type": "object", "properties": map[string]any{}}, params)

	params, err = toolParameters(nil)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"type": "object", "properties": map[string]any{}}, params)

	_, err = toolParameters(json.RawMessage(`[1]`))
	require.Error(t, err)
}

func TestResultContent_ConvertsMCPContentParts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		want      string
		wantError bool
	}{
		{name: "text parts joined", raw: `{"content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}`, want: "a\nb"},
		{name: "error flag", raw: `{"content":[{"type":"text","text":"boom"}],"isError":true}`, want: "boom", wantError: true},
		{name: "image summarized", raw: `{"content":[{"type":"image","data":"AAAA","mimeType":"image/png"}]}`, want: "[image content (image/png) omitted: tool results are text-only]"},
		{name: "embedded resource text", raw: `{"content":[{"type":"resource","resource":{"uri":"file:///a","text":"body"}}]}`, want: "body"},
		{name: "embedded resource uri", raw: `{"content":[{"type":"resource","resource":{"uri":"file:///a","blob":"AA"}}]}`, want: "[embedded resource file:///a]"},
		{name: "resource link", raw: `{"content":[{"type":"resource_link","uri":"file:///a","name":"a"}]}`, want: "[resource link a: file:///a]"},
		{name: "structured only", raw: `{"content":[],"structuredContent":{"id":1}}`, want: `{"id":1}`},
		{name: "empty", raw: `{}`, want: emptyResultContent},
		{name: "not an object", raw: `"plain"`, want: `"plain"`},
		{name: "unknown part kept as json", raw: `{"content":[{"type":"custom","x":1}]}`, want: `{"type":"custom","x":1}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, isError := resultContent(json.RawMessage(tt.raw))
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantError, isError)
		})
	}
}

func TestBridge_DiscoverAdvertisesNamespacedToolsWithProvenanceAndSchema(t *testing.T) {
	t.Parallel()

	bridge := newTestBridge(t, helperServer(t))

	defs, errs := bridge.Discover(t.Context())
	require.Empty(t, errs)
	require.Len(t, defs, 3)

	byName := make(map[string]llm.ToolDefinition, len(defs))
	for _, def := range defs {
		byName[def.Name] = def
	}

	search := byName["mcp__tracker__search"]
	assert.Contains(t, search.Description, `[MCP server "tracker", tool "Search issues"]`)
	assert.Contains(t, search.Description, "not a built-in atteler tool")
	assert.Contains(t, search.Description, "Search the issue tracker.")
	assert.Equal(t, []any{"query"}, search.Parameters["required"])
	properties, ok := search.Parameters["properties"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"type": "string", "enum": []any{"open", "closed"}}, properties["state"])

	assert.Contains(t, byName, "mcp__tracker__create_issue")
	assert.True(t, bridge.Handles("mcp__tracker__create_issue"))
	assert.False(t, bridge.Handles("mcp__tracker__missing"))

	again, errs := bridge.Discover(t.Context())
	assert.Empty(t, errs)
	assert.Equal(t, defs, again)
}

func TestBridge_DiscoverSkipsFailingServerAndKeepsOthers(t *testing.T) {
	t.Parallel()

	broken := mcp.Server{Name: "broken", Command: "/nonexistent/atteler-mcp-server"}
	bridge := newTestBridge(t, broken, helperServer(t))

	defs, errs := bridge.Discover(t.Context())
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), `mcp server "broken"`)
	assert.Len(t, defs, 3)

	_, errs = bridge.Discover(t.Context())
	assert.Empty(t, errs, "discovery errors are reported once")
}

func TestBridge_DiscoverReportsToolNameCollision(t *testing.T) {
	t.Parallel()

	bridge := &Bridge{tools: map[string]boundTool{}}

	server := mcp.Server{Name: "s"}
	errs := bridge.bindServerTools(server, []mcp.Tool{
		{Name: "a.b", InputSchema: json.RawMessage(`{}`)},
		{Name: "a_b", InputSchema: json.RawMessage(`{}`)},
	})

	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Error(), `name "mcp__s__a_b" is already used by s/a.b`)
	assert.Len(t, bridge.defs, 1)
}

func TestBridge_ExecuteReturnsResultsAndEmitsReceipts(t *testing.T) {
	t.Parallel()

	bridge := newTestBridge(t, helperServer(t))
	_, errs := bridge.Discover(t.Context())
	require.Empty(t, errs)

	observer := &recordingObserver{}
	ctx := events.WithEmitter(t.Context(), events.NewRunnerWithLoggerAndObservers(nil, nil, observer), events.Event{SessionID: "s1"})

	result := bridge.Execute(ctx, llm.ToolCall{ID: "c1", Name: "mcp__tracker__search", Input: map[string]any{"query": "flaky"}})
	assert.Equal(t, llm.ToolResult{ToolCallID: "c1", Content: "found 2 issues for flaky"}, result)

	result = bridge.Execute(ctx, llm.ToolCall{ID: "c2", Name: "mcp__tracker__create_issue", Input: map[string]any{"title": "t"}})
	assert.Equal(t, llm.ToolResult{ToolCallID: "c2", Content: `{"id":42,"title":"t"}`}, result)

	result = bridge.Execute(ctx, llm.ToolCall{ID: "c3", Name: "mcp__tracker__explode"})
	assert.Equal(t, llm.ToolResult{ToolCallID: "c3", Content: "backend unavailable", IsError: true}, result)

	result = bridge.Execute(ctx, llm.ToolCall{ID: "c4", Name: "mcp__tracker__search", Input: map[string]any{}})
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content, "MCP tool tracker/search failed")

	result = bridge.Execute(ctx, llm.ToolCall{ID: "c5", Name: "mcp__tracker__missing"})
	assert.Equal(t, llm.ToolResult{ToolCallID: "c5", Content: "unknown MCP tool: mcp__tracker__missing", IsError: true}, result)

	receipts := observer.Events()
	require.Len(t, receipts, 4, "unknown tools never reach a server, so they get no receipt")

	first := receipts[0]
	assert.Equal(t, events.ToolExecute, first.Type)
	assert.Equal(t, "s1", first.SessionID)
	assert.Equal(t, "mcp__tracker__search", first.Metadata["tool"])
	assert.Equal(t, "c1", first.Metadata["tool_call_id"])
	assert.Equal(t, "tracker", first.Metadata["mcp_server"])
	assert.Equal(t, "search", first.Metadata["mcp_tool"])
	assert.Equal(t, "ok", first.Metadata["status"])
	assert.Equal(t, "query", first.Metadata["argument_keys"])
	assert.NotEmpty(t, first.Metadata["duration_ms"])
	assert.NotContains(t, fmt.Sprint(first.Metadata), "flaky", "receipts never carry argument values")

	assert.Equal(t, "create.issue", receipts[1].Metadata["mcp_tool"])
	assert.Equal(t, "error", receipts[2].Metadata["status"])
	assert.Equal(t, "failed", receipts[3].Metadata["status"])
	assert.NotEmpty(t, receipts[3].Error)
}

func TestBridge_WrapPolicyDecidesMCPCallsByAutonomy(t *testing.T) {
	t.Parallel()

	bridge := &Bridge{tools: map[string]boundTool{
		"mcp__s__read": {server: mcp.Server{Name: "s"}, tool: mcp.Tool{Name: "read", Annotations: map[string]any{"readOnlyHint": true}}},
		"mcp__s__drop": {server: mcp.Server{Name: "s"}, tool: mcp.Tool{Name: "drop", Annotations: map[string]any{"destructiveHint": true}}},
		"mcp__s__post": {server: mcp.Server{Name: "s"}, tool: mcp.Tool{Name: "post"}},
	}}

	nextCalled := false
	next := func(context.Context, llm.ToolCall, llm.AgentLoopBudgetSnapshot) llm.ToolPolicyDecision {
		nextCalled = true

		return llm.ToolPolicyDecision{Verdict: llm.ToolPolicyAllow, MatchedRule: "next"}
	}

	tests := []struct {
		level   autonomy.Level
		tool    string
		verdict llm.ToolPolicyVerdict
		rule    string
	}{
		{autonomy.Low, "mcp__s__read", llm.ToolPolicyDeny, RuleDenyAutonomyLow},
		{autonomy.Medium, "mcp__s__read", llm.ToolPolicyAllow, RuleAllowReadOnly},
		{autonomy.Medium, "mcp__s__post", llm.ToolPolicyRequireConfirm, RuleConfirmDefault},
		{autonomy.Medium, "mcp__s__drop", llm.ToolPolicyRequireConfirm, RuleConfirmDefault},
		{autonomy.High, "mcp__s__drop", llm.ToolPolicyAllow, RuleAllowAutonomy},
		{autonomy.Full, "mcp__s__post", llm.ToolPolicyAllow, RuleAllowAutonomy},
		{autonomy.High, "mcp__s__missing", llm.ToolPolicyDeny, RuleDenyUnknownTool},
	}

	for _, tt := range tests {
		decision := bridge.WrapPolicy(tt.level, next)(t.Context(), llm.ToolCall{Name: tt.tool}, llm.AgentLoopBudgetSnapshot{})
		assert.Equal(t, tt.verdict, decision.Verdict, "%s %s", tt.level, tt.tool)
		assert.Equal(t, tt.rule, decision.MatchedRule, "%s %s", tt.level, tt.tool)
	}

	assert.False(t, nextCalled, "MCP calls never reach the built-in policy")

	decision := bridge.WrapPolicy(autonomy.Medium, next)(t.Context(), llm.ToolCall{Name: "mcp__s__drop"}, llm.AgentLoopBudgetSnapshot{})
	assert.Contains(t, decision.Reason, "marked destructive")

	decision = bridge.WrapPolicy(autonomy.Low, next)(t.Context(), llm.ToolCall{Name: "bash"}, llm.AgentLoopBudgetSnapshot{})
	assert.Equal(t, "next", decision.MatchedRule)
	assert.True(t, nextCalled)
}

func TestBridge_ToolsForAutonomyAdvertisesNothingAtLowWithoutStartingServers(t *testing.T) {
	t.Parallel()

	bridge := newTestBridge(t, mcp.Server{Name: "broken", Command: "/nonexistent/atteler-mcp-server"})

	defs, errs := bridge.ToolsForAutonomy(t.Context(), autonomy.Low)
	assert.Nil(t, defs)
	assert.Nil(t, errs)
	assert.False(t, bridge.discovered, "low autonomy never starts a server")

	_, errs = bridge.ToolsForAutonomy(t.Context(), autonomy.Medium)
	assert.Len(t, errs, 1)
}

func TestAgentLoop_ModelCallsMCPToolAndReadsResult(t *testing.T) {
	t.Parallel()

	bridge := newTestBridge(t, helperServer(t))
	defs, errs := bridge.ToolsForAutonomy(t.Context(), autonomy.Medium)
	require.Empty(t, errs)

	provider := &scriptedProvider{responses: []*llm.Response{
		{
			Model:      "test-model",
			StopReason: llm.StopToolUse,
			ToolCalls: []llm.ToolCall{{
				ID:    "call-1",
				Name:  "mcp__tracker__search",
				Input: map[string]any{"query": "login bug"},
			}},
		},
		{Model: "test-model", Content: "There are 2 issues.", StopReason: llm.StopEndTurn},
	}}
	reg := llm.NewRegistry()
	reg.Register(provider)

	builtinCalled := false
	builtin := func(_ context.Context, call llm.ToolCall) llm.ToolResult {
		builtinCalled = true

		return llm.ToolResult{ToolCallID: call.ID, Content: "builtin"}
	}

	resp, _, err := llm.AgentLoop(
		t.Context(),
		reg,
		llm.CompleteParams{
			Model:    "test-model",
			Messages: []llm.Message{{Role: llm.RoleUser, Content: "how many login bugs?"}},
			Tools:    append(llm.DefaultTools(), defs...),
		},
		nil,
		bridge.WrapExecutor(builtin),
		llm.AgentLoopConfig{
			Autonomy: autonomy.Medium,
			Policy:   bridge.WrapPolicy(autonomy.Medium, llm.DefaultToolPolicyForAutonomy(autonomy.Medium)),
		},
	)
	require.NoError(t, err)
	assert.Equal(t, "There are 2 issues.", resp.Content)
	assert.False(t, builtinCalled)

	require.Len(t, provider.seen, 2)

	var toolNames []string
	for _, tool := range provider.seen[0].Tools {
		toolNames = append(toolNames, tool.Name)
	}

	assert.Contains(t, toolNames, "mcp__tracker__search")

	var fedBack *llm.ToolResult

	for _, message := range provider.seen[1].Messages {
		if message.ToolResult != nil {
			fedBack = message.ToolResult
		}
	}

	require.NotNil(t, fedBack)
	assert.Equal(t, "call-1", fedBack.ToolCallID)
	assert.Equal(t, "found 2 issues for login bug", fedBack.Content)
	assert.False(t, fedBack.IsError)
}

type scriptedProvider struct {
	responses []*llm.Response
	seen      []llm.CompleteParams
	mu        sync.Mutex
}

func (p *scriptedProvider) Name() string                                  { return "test" }
func (p *scriptedProvider) Models() []string                              { return []string{"test-model"} }
func (p *scriptedProvider) HealthCheck(context.Context) error             { return nil }
func (p *scriptedProvider) ModelContextWindow(string) int                 { return 0 }
func (p *scriptedProvider) FetchModels(context.Context) ([]string, error) { return p.Models(), nil }

func (p *scriptedProvider) Complete(_ context.Context, params llm.CompleteParams) (*llm.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if len(p.seen) >= len(p.responses) {
		return nil, fmt.Errorf("unexpected model call %d", len(p.seen)+1)
	}

	p.seen = append(p.seen, params)

	return p.responses[len(p.seen)-1], nil
}

type recordingObserver struct {
	events []events.Event
	mu     sync.Mutex
}

func (o *recordingObserver) ObserveEvent(_ context.Context, event events.Event) error {
	o.mu.Lock()
	defer o.mu.Unlock()

	if event.Type == events.ToolExecute {
		o.events = append(o.events, event)
	}

	return nil
}

func (o *recordingObserver) Events() []events.Event {
	o.mu.Lock()
	defer o.mu.Unlock()

	return append([]events.Event(nil), o.events...)
}
