// Package mcptest provides a minimal stdio MCP server for tests, in the
// spirit of net/http/httptest. A test binary re-executes itself as the server
// process and calls Serve from an env-gated test function.
package mcptest

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/tommoulard/atteler/pkg/mcp"
)

const (
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	maxLineBytes       = 1024 * 1024
)

// Tool is one tool the fake server advertises. Handler returns the
// tools/call result object (for example {"content": [...]}).
type Tool struct {
	Handler    func(arguments map[string]any) map[string]any
	Definition mcp.Tool
}

// TextResult returns a tools/call result with one text content part.
func TextResult(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []any{map[string]any{"type": "text", "text": text}},
		"isError": isError,
	}
}

type request struct {
	Method string          `json:"method"`
	ID     json.RawMessage `json:"id"`
	Params json.RawMessage `json:"params"`
}

type responseError struct {
	Message string `json:"message"`
	Code    int    `json:"code"`
}

type response struct {
	Result  any             `json:"result,omitempty"`
	Error   *responseError  `json:"error,omitempty"`
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
}

// Serve answers newline-delimited JSON-RPC requests from in until in closes.
// It supports initialize, ping, tools/list, and tools/call.
func Serve(in io.Reader, out io.Writer, tools []Tool) error {
	byName := make(map[string]Tool, len(tools))
	definitions := make([]mcp.Tool, 0, len(tools))

	for i := range tools {
		byName[tools[i].Definition.Name] = tools[i]
		definitions = append(definitions, tools[i].Definition)
	}

	scanner := bufio.NewScanner(in)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)

	encoder := json.NewEncoder(out)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var req request
		if err := json.Unmarshal([]byte(line), &req); err != nil {
			return fmt.Errorf("decode request: %w", err)
		}

		// Notifications carry no id and get no response.
		if len(req.ID) == 0 {
			continue
		}

		resp := response{JSONRPC: "2.0", ID: req.ID}
		resp.Result, resp.Error = handle(req, byName, definitions)

		if err := encoder.Encode(resp); err != nil {
			return fmt.Errorf("encode response: %w", err)
		}
	}

	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read requests: %w", err)
	}

	return nil
}

func handle(req request, byName map[string]Tool, definitions []mcp.Tool) (any, *responseError) {
	switch req.Method {
	case "initialize":
		return map[string]any{
			"protocolVersion": mcp.DefaultProtocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "mcptest", "version": "1.0.0"},
		}, nil
	case "ping":
		return map[string]any{}, nil
	case "tools/list":
		return map[string]any{"tools": definitions}, nil
	case "tools/call":
		var params mcp.CallToolParams
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, &responseError{Code: codeInvalidParams, Message: err.Error()}
		}

		tool, ok := byName[params.Name]
		if !ok || tool.Handler == nil {
			return nil, &responseError{Code: codeInvalidParams, Message: "unknown tool " + params.Name}
		}

		return tool.Handler(params.Arguments), nil
	default:
		return nil, &responseError{Code: codeMethodNotFound, Message: "method not found: " + req.Method}
	}
}
