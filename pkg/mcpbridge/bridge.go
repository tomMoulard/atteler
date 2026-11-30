// Package mcpbridge exposes the tools of configured MCP servers to the agent
// loop. It translates discovered MCP tools into llm.ToolDefinitions under
// namespaced names (mcp__<server>__<tool>), routes model tool calls to the
// owning server through a session pool, applies the autonomy policy for MCP
// tool calls, and emits a tool_execute receipt for every call.
//
// A Bridge is created per run (one TUI session or one headless run) and owns
// the server processes it starts; callers must Close it.
package mcpbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	appconfig "github.com/tommoulard/atteler/pkg/config"
	"github.com/tommoulard/atteler/pkg/events"
	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/mcp"
)

const (
	// ToolNamePrefix marks a model-facing tool name as an MCP tool.
	ToolNamePrefix = "mcp__"

	toolNameSeparator = "__"
	// maxToolNameLength is the strictest provider limit (OpenAI function names).
	maxToolNameLength = 64
	toolNameHashBytes = 4
)

// ErrUnknownTool reports a tool name that no discovered MCP server provides.
var ErrUnknownTool = errors.New("unknown MCP tool")

type boundTool struct {
	tool   mcp.Tool
	server mcp.Server
}

// Bridge connects configured MCP servers to the agent loop. It is safe for
// concurrent use. The zero value is not usable; a nil *Bridge is a valid
// "no MCP servers" bridge whose methods are no-ops.
//
//nolint:govet // Mutex stays next to the state it guards.
type Bridge struct {
	pool    *mcp.SessionPool
	servers []mcp.Server

	mu         sync.Mutex
	discovered bool
	tools      map[string]boundTool
	defs       []llm.ToolDefinition
}

// New returns a bridge for servers, or nil when servers is empty. Server
// processes start lazily on the first Discover call.
func New(servers []mcp.Server, opts mcp.SessionOptions) *Bridge {
	if len(servers) == 0 {
		return nil
	}

	return &Bridge{
		pool:    mcp.NewSessionPool(opts),
		servers: append([]mcp.Server(nil), servers...),
		tools:   make(map[string]boundTool),
	}
}

// ServersFromConfig converts the enabled entries of cfg into MCP servers,
// sorted by name so tool discovery order is stable.
func ServersFromConfig(cfg appconfig.MCPConfig) []mcp.Server {
	names := make([]string, 0, len(cfg.Servers))
	for name, server := range cfg.Servers {
		if server.Disabled || strings.TrimSpace(name) == "" || strings.TrimSpace(server.Command) == "" {
			continue
		}

		names = append(names, name)
	}

	sort.Strings(names)

	servers := make([]mcp.Server, 0, len(names))
	for _, name := range names {
		server := cfg.Servers[name]
		servers = append(servers, mcp.Server{
			Name:    strings.TrimSpace(name),
			Command: strings.TrimSpace(server.Command),
			Args:    append([]string(nil), server.Args...),
			Env:     maps.Clone(server.Env),
			CWD:     strings.TrimSpace(server.CWD),
		})
	}

	return servers
}

// Servers returns the servers this bridge was configured with.
func (b *Bridge) Servers() []mcp.Server {
	if b == nil {
		return nil
	}

	return append([]mcp.Server(nil), b.servers...)
}

// Discover starts every configured server, lists its tools, and returns the
// model-facing tool definitions. Only the first call does the work; later
// calls return the cached definitions and no errors. A server that fails to
// start or list tools is skipped and reported in the returned errors, so one
// broken server never blocks the others.
func (b *Bridge) Discover(ctx context.Context) ([]llm.ToolDefinition, []error) {
	if b == nil {
		return nil, nil
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	if b.discovered {
		return cloneDefinitions(b.defs), nil
	}

	b.discovered = true

	var errs []error

	for _, server := range b.servers {
		tools, err := b.pool.ListTools(ctx, server)
		if err != nil {
			errs = append(errs, fmt.Errorf("mcp server %q: %w", server.Name, err))

			continue
		}

		errs = append(errs, b.bindServerTools(server, tools)...)
	}

	return cloneDefinitions(b.defs), errs
}

func (b *Bridge) bindServerTools(server mcp.Server, tools []mcp.Tool) []error {
	var errs []error

	for _, tool := range tools {
		name := ToolName(server.Name, tool.Name)
		if existing, ok := b.tools[name]; ok {
			errs = append(errs, fmt.Errorf(
				"mcp server %q: tool %q skipped: name %q is already used by %s/%s",
				server.Name, tool.Name, name, existing.server.Name, existing.tool.Name,
			))

			continue
		}

		params, err := toolParameters(tool.InputSchema)
		if err != nil {
			errs = append(errs, fmt.Errorf("mcp server %q: tool %q skipped: %w", server.Name, tool.Name, err))

			continue
		}

		b.tools[name] = boundTool{server: server, tool: tool}
		b.defs = append(b.defs, llm.ToolDefinition{
			Name:        name,
			Description: toolDescription(server.Name, tool),
			Parameters:  params,
		})
	}

	return errs
}

// Handles reports whether name is a tool this bridge discovered.
func (b *Bridge) Handles(name string) bool {
	_, ok := b.lookup(name)

	return ok
}

func (b *Bridge) lookup(name string) (boundTool, bool) {
	if b == nil {
		return boundTool{}, false
	}

	b.mu.Lock()
	defer b.mu.Unlock()

	bound, ok := b.tools[strings.TrimSpace(name)]

	return bound, ok
}

// Execute runs an MCP tool call on its server and converts the MCP result into
// a tool result for the model. Every call emits a tool_execute receipt.
func (b *Bridge) Execute(ctx context.Context, call llm.ToolCall) llm.ToolResult {
	bound, ok := b.lookup(call.Name)
	if !ok {
		return llm.ToolResult{
			ToolCallID: call.ID,
			Content:    fmt.Sprintf("%v: %s", ErrUnknownTool, call.Name),
			IsError:    true,
		}
	}

	args := call.Input
	if args == nil {
		args = map[string]any{}
	}

	started := time.Now()
	resp, err := b.pool.CallTool(ctx, bound.server, bound.tool.Name, args)
	duration := time.Since(started)

	result := llm.ToolResult{ToolCallID: call.ID}

	status := receiptStatusOK

	switch {
	case err != nil:
		status = receiptStatusFailed
		result.Content = fmt.Sprintf("MCP tool %s/%s failed: %v", bound.server.Name, bound.tool.Name, err)
		result.IsError = true
	case resp.Error != nil:
		status = receiptStatusError
		result.Content = fmt.Sprintf("MCP tool %s/%s returned error %d: %s", bound.server.Name, bound.tool.Name, resp.Error.Code, resp.Error.Message)
		result.IsError = true
	default:
		result.Content, result.IsError = resultContent(resp.Result)
		if result.IsError {
			status = receiptStatusError
		}
	}

	emitReceipt(ctx, receipt{
		call:     call,
		bound:    bound,
		status:   status,
		duration: duration,
		err:      err,
	})

	return result
}

// WrapExecutor routes MCP tool calls to the bridge and every other call to
// next. A nil bridge returns next unchanged.
func (b *Bridge) WrapExecutor(next llm.ToolExecutor) llm.ToolExecutor {
	if b == nil {
		return next
	}

	return func(ctx context.Context, call llm.ToolCall) llm.ToolResult {
		if IsToolName(call.Name) {
			return b.Execute(ctx, call)
		}

		return next(ctx, call)
	}
}

// Close shuts down every server process the bridge started.
func (b *Bridge) Close(ctx context.Context) error {
	if b == nil {
		return nil
	}

	if err := b.pool.CloseAll(ctx); err != nil {
		return fmt.Errorf("close mcp sessions: %w", err)
	}

	return nil
}

// IsToolName reports whether name uses the MCP tool namespace.
func IsToolName(name string) bool {
	return strings.HasPrefix(strings.TrimSpace(name), ToolNamePrefix)
}

// ToolName returns the model-facing name for tool on server:
// mcp__<server>__<tool>. Characters that providers reject are replaced with
// "_", and names over 64 characters are shortened with a stable hash suffix.
func ToolName(server, tool string) string {
	name := ToolNamePrefix + sanitizeNamePart(server) + toolNameSeparator + sanitizeNamePart(tool)
	if len(name) <= maxToolNameLength {
		return name
	}

	sum := sha256.Sum256([]byte(server + "\x00" + tool))
	suffix := "_" + hex.EncodeToString(sum[:toolNameHashBytes])

	return name[:maxToolNameLength-len(suffix)] + suffix
}

func sanitizeNamePart(part string) string {
	part = strings.TrimSpace(part)
	if part == "" {
		return "_"
	}

	var out strings.Builder

	out.Grow(len(part))

	for _, r := range part {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
			out.WriteRune(r)
		default:
			out.WriteByte('_')
		}
	}

	return out.String()
}

// toolParameters decodes an MCP input schema into the provider-facing JSON
// schema. The schema is kept as-is so the model sees the server's own
// property descriptions, enums, and required fields; only an object type and
// an empty properties map are filled in when missing, because providers
// reject function schemas without them.
func toolParameters(schema json.RawMessage) (map[string]any, error) {
	params := map[string]any{}

	if len(schema) > 0 {
		if err := json.Unmarshal(schema, &params); err != nil {
			return nil, fmt.Errorf("decode input schema: %w", err)
		}

		if params == nil {
			params = map[string]any{}
		}
	}

	if _, ok := params["type"]; !ok {
		params["type"] = "object"
	}

	if params["type"] == "object" && params["properties"] == nil {
		params["properties"] = map[string]any{}
	}

	return params, nil
}

func toolDescription(server string, tool mcp.Tool) string {
	label := strings.TrimSpace(tool.Title)
	if label == "" {
		label = tool.Name
	}

	header := fmt.Sprintf("[MCP server %q, tool %q] External tool provided by a Model Context Protocol server, not a built-in atteler tool.", server, label)

	description := strings.TrimSpace(tool.Description)
	if description == "" {
		return header
	}

	return header + "\n\n" + description
}

func cloneDefinitions(defs []llm.ToolDefinition) []llm.ToolDefinition {
	if len(defs) == 0 {
		return nil
	}

	return append([]llm.ToolDefinition(nil), defs...)
}

const (
	receiptStatusOK     = "ok"
	receiptStatusError  = "error"
	receiptStatusFailed = "failed"
)

type receipt struct {
	err      error
	call     llm.ToolCall
	status   string
	bound    boundTool
	duration time.Duration
}

// emitReceipt records which server and tool ran, which argument keys the model
// sent (never their values), the outcome, and the duration, so hooks and the
// event ledger can explain why a run kept calling a tool.
func emitReceipt(ctx context.Context, r receipt) {
	event := events.Event{
		Type: events.ToolExecute,
		Metadata: map[string]string{
			"tool":          strings.TrimSpace(r.call.Name),
			"tool_call_id":  r.call.ID,
			"mcp_server":    r.bound.server.Name,
			"mcp_tool":      r.bound.tool.Name,
			"status":        r.status,
			"duration_ms":   strconv.FormatInt(r.duration.Milliseconds(), 10),
			"argument_keys": strings.Join(sortedKeys(r.call.Input), ","),
		},
	}
	if r.err != nil {
		event.Error = r.err.Error()
	}

	if err := events.EmitFromContext(ctx, event); err != nil {
		slog.Debug("emit mcp tool receipt", "tool", r.call.Name, "error", err)
	}
}

func sortedKeys(in map[string]any) []string {
	keys := make([]string, 0, len(in))
	for key := range in {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}
