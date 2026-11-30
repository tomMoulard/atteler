package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/tommoulard/atteler/pkg/agent"
	"github.com/tommoulard/atteler/pkg/autonomy"
	appconfig "github.com/tommoulard/atteler/pkg/config"
	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/mcp"
	"github.com/tommoulard/atteler/pkg/mcpbridge"
	attshell "github.com/tommoulard/atteler/pkg/shell"
)

const mcpToolBridgeCloseTimeout = 5 * time.Second

// newMCPToolBridge returns the bridge that offers the tools of the configured
// MCP servers (mcp.servers, including servers imported from Claude Code,
// Codex, and OpenCode) to the agent loop, or nil when none is enabled. No
// server process starts until a tool-using request first needs the tools.
func newMCPToolBridge(cfg appconfig.Config, level autonomy.Level) *mcpbridge.Bridge {
	return mcpbridge.New(mcpbridge.ServersFromConfig(cfg.MCP), mcp.SessionOptions{
		Audit: attshell.AuditContext{
			Caller:   "atteler.mcp.agent_tool",
			Autonomy: autonomy.Normalize(level).String(),
		},
	})
}

// mcpToolsForAgent returns the MCP tool definitions to advertise for one
// request: none at low autonomy, and only the tools the active agent grants.
// Servers that fail to start are reported on warnings and skipped.
func mcpToolsForAgent(
	ctx context.Context,
	bridge *mcpbridge.Bridge,
	level autonomy.Level,
	activeAgent agentSelection,
	warnings io.Writer,
) []llm.ToolDefinition {
	tools, errs := bridge.ToolsForAutonomy(ctx, level)
	for _, err := range errs {
		if warnings != nil {
			fmt.Fprintln(warnings, "warning: "+err.Error())
		}
	}

	if activeAgent.ok {
		tools = activeAgent.agent.FilterTools(tools)
	}

	return tools
}

// agentToolPolicy combines the built-in autonomy policy, the MCP autonomy
// policy, and the active agent's tool grants.
func agentToolPolicy(level autonomy.Level, bridge *mcpbridge.Bridge, activeAgent agent.Agent, hasAgent bool) llm.ToolPolicy {
	return toolPolicyForAgent(bridge.WrapPolicy(level, llm.DefaultToolPolicyForAutonomy(level)), activeAgent, hasAgent)
}

func closeMCPToolBridge(ctx context.Context, bridge *mcpbridge.Bridge) {
	if bridge == nil {
		return
	}

	closeCtx, cancel := context.WithTimeout(ctx, mcpToolBridgeCloseTimeout)
	defer cancel()

	if err := bridge.Close(closeCtx); err != nil {
		slog.Warn("close MCP tool servers", "error", err)
	}
}
