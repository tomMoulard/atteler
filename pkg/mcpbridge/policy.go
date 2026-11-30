package mcpbridge

import (
	"context"
	"fmt"

	"github.com/tommoulard/atteler/pkg/autonomy"
	"github.com/tommoulard/atteler/pkg/llm"
)

// Policy rule names recorded in agent-loop checkpoints.
const (
	RuleDenyUnknownTool = "mcp.deny.unknown_tool"
	RuleDenyAutonomyLow = "autonomy.deny.mcp_tool"
	RuleAllowReadOnly   = "mcp.allow.read_only_hint"
	RuleConfirmDefault  = "mcp.confirm.default"
	RuleAllowAutonomy   = "mcp.allow.autonomy"
)

// ToolsForAutonomy returns the MCP tool definitions to advertise at level.
// Low autonomy is advisory-only, so it advertises no MCP tools and does not
// start any server.
func (b *Bridge) ToolsForAutonomy(ctx context.Context, level autonomy.Level) ([]llm.ToolDefinition, []error) {
	if b == nil || autonomy.Normalize(level) == autonomy.Low {
		return nil, nil
	}

	return b.Discover(ctx)
}

// WrapPolicy decides MCP tool calls by autonomy and passes every other call to
// next. The central permission policy still applies when the call runs,
// because the MCP session evaluates "mcp tool <server>/<tool>" itself.
//
//   - low: denied (advisory-only).
//   - medium: allowed when the server marks the tool read-only
//     (annotations.readOnlyHint), otherwise the human must confirm.
//   - high, full: allowed.
func (b *Bridge) WrapPolicy(level autonomy.Level, next llm.ToolPolicy) llm.ToolPolicy {
	if b == nil {
		return next
	}

	level = autonomy.Normalize(level)

	return func(ctx context.Context, call llm.ToolCall, budget llm.AgentLoopBudgetSnapshot) llm.ToolPolicyDecision {
		if !IsToolName(call.Name) {
			return next(ctx, call, budget)
		}

		bound, ok := b.lookup(call.Name)
		if !ok {
			return llm.ToolPolicyDecision{
				Verdict:     llm.ToolPolicyDeny,
				Reason:      fmt.Sprintf("%v: %s", ErrUnknownTool, call.Name),
				MatchedRule: RuleDenyUnknownTool,
			}
		}

		return autonomyDecision(level, bound)
	}
}

func autonomyDecision(level autonomy.Level, bound boundTool) llm.ToolPolicyDecision {
	label := bound.server.Name + "/" + bound.tool.Name

	switch level {
	case autonomy.Low:
		return llm.ToolPolicyDecision{
			Verdict:     llm.ToolPolicyDeny,
			Reason:      fmt.Sprintf("autonomy %s is advisory-only; MCP tool %s is not allowed", level, label),
			MatchedRule: RuleDenyAutonomyLow,
		}
	case autonomy.Medium:
		if annotationTrue(bound.tool.Annotations, "readOnlyHint") {
			return llm.ToolPolicyDecision{
				Verdict:     llm.ToolPolicyAllow,
				Reason:      fmt.Sprintf("MCP tool %s is marked read-only by its server", label),
				MatchedRule: RuleAllowReadOnly,
			}
		}

		reason := fmt.Sprintf("MCP tool %s may change external state; confirm before running it", label)
		if annotationTrue(bound.tool.Annotations, "destructiveHint") {
			reason = fmt.Sprintf("MCP tool %s is marked destructive by its server; confirm before running it", label)
		}

		return llm.ToolPolicyDecision{
			Verdict:     llm.ToolPolicyRequireConfirm,
			Reason:      reason,
			MatchedRule: RuleConfirmDefault,
		}
	default:
		return llm.ToolPolicyDecision{
			Verdict:     llm.ToolPolicyAllow,
			Reason:      fmt.Sprintf("autonomy %s allows MCP tool %s", level, label),
			MatchedRule: RuleAllowAutonomy,
		}
	}
}

func annotationTrue(annotations map[string]any, key string) bool {
	value, ok := annotations[key].(bool)

	return ok && value
}
