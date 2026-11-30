package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Sibling harnesses store MCP servers in three shapes:
//
//   - Claude Code: `mcpServers.<name>` in ~/.claude.json (user scope) and
//     `projects.<abs path>.mcpServers.<name>` (local scope), each with
//     command, args, env, and an optional transport `type`.
//   - Codex: `[mcp_servers.<name>]` tables with command, args, env, cwd,
//     and an optional `enabled` flag.
//   - OpenCode: `mcp.<name>` objects with `type: local`, a `command` array,
//     `environment`, and an optional `enabled` flag.
//
// Atteler only runs stdio servers, so remote (HTTP/SSE) entries are reported
// as ignored instead of being silently dropped.

const mcpTransportStdio = "stdio"

var (
	claudeMCPServerSchema = stringSet("type", "command", "args", "env")
	codexMCPServerSchema  = stringSet(
		"command",
		"args",
		"env",
		"cwd",
		"enabled",
		"startup_timeout_sec",
		"startup_timeout_ms",
		"tool_timeout_sec",
	)
	openCodeMCPServerSchema = stringSet("type", "command", "environment", "enabled")
)

func parseClaudeConfigWithDiagnostics(source string, data []byte) (Config, []Diagnostic) {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = ""
	}

	return parseClaudeConfigForDirWithDiagnostics(source, data, cwd)
}

func parseClaudeConfigForDirWithDiagnostics(source string, data []byte, cwd string) (Config, []Diagnostic) {
	raw, diagnostics, ok := decodeJSONCMap(source, "claude", data)
	if !ok {
		return Config{}, diagnostics
	}

	collector := newDiagnosticCollector("claude", source)
	cfg := genericJSONHarnessConfig(raw, collector, providerClaudeCode)
	addClaudeMCPServers(&cfg, raw, cwd, collector)

	diagnostics = append(diagnostics, collector.all()...)

	return cfg, diagnostics
}

func addClaudeMCPServers(cfg *Config, raw map[string]any, cwd string, collector *diagnosticCollector) {
	if servers, ok := mapAt(raw, collector, "mcpServers"); ok {
		addClaudeMCPServerMap(cfg, servers, "mcpServers", collector)
	}

	projects, ok := raw["projects"].(map[string]any)
	if !ok || strings.TrimSpace(cwd) == "" {
		return
	}

	projectPath, project := nearestClaudeProject(projects, cwd)
	if project == nil {
		return
	}

	// Local-scope servers override user-scope servers with the same name,
	// matching Claude Code's own precedence.
	if servers, ok := project["mcpServers"].(map[string]any); ok {
		addClaudeMCPServerMap(cfg, servers, joinPath("projects", projectPath, "mcpServers"), collector)
	}
}

func nearestClaudeProject(projects map[string]any, cwd string) (projectPath string, project map[string]any) {
	dir := filepath.Clean(cwd)
	for {
		if project, ok := projects[dir].(map[string]any); ok {
			return dir, project
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}

		dir = parent
	}
}

func addClaudeMCPServerMap(cfg *Config, servers map[string]any, prefix string, collector *diagnosticCollector) {
	for _, name := range sortedMapKeys(servers) {
		path := joinPath(prefix, name)

		values, ok := servers[name].(map[string]any)
		if !ok {
			collector.warnf(path, "ignored MCP server: expected object, got %s", typeName(servers[name]))

			continue
		}

		warnUnsupportedKeys(values, claudeMCPServerSchema, collector, path)

		transport := stringAt(values, collector, joinPath(path, "type"), "type")
		if transport != "" && !strings.EqualFold(transport, mcpTransportStdio) {
			collector.warnf(path, "ignored MCP server: transport %q is not supported; atteler runs stdio servers only", transport)

			continue
		}

		server := MCPServerConfig{
			Command: stringAt(values, collector, joinPath(path, "command"), "command"),
			Args:    stringListAt(values, collector, joinPath(path, "args"), "args"),
			Env:     stringMapAt(values, collector, joinPath(path, "env"), "env"),
		}
		setImportedMCPServer(cfg, name, server, path, collector)
	}
}

func addCodexMCPServers(cfg *Config, raw map[string]any, collector *diagnosticCollector) {
	servers, ok := mapAt(raw, collector, "mcp_servers")
	if !ok {
		return
	}

	for _, name := range sortedMapKeys(servers) {
		path := joinPath("mcp_servers", name)

		values, ok := servers[name].(map[string]any)
		if !ok {
			collector.warnf(path, "ignored MCP server: expected table, got %s", typeName(servers[name]))

			continue
		}

		warnUnsupportedKeys(values, codexMCPServerSchema, collector, path)

		if _, remote := values["url"]; remote {
			collector.warnf(path, "ignored MCP server: streamable HTTP servers are not supported; atteler runs stdio servers only")

			continue
		}

		server := MCPServerConfig{
			Command: stringAt(values, collector, joinPath(path, "command"), "command"),
			Args:    stringListAt(values, collector, joinPath(path, "args"), "args"),
			Env:     stringMapAt(values, collector, joinPath(path, "env"), "env"),
			CWD:     stringAt(values, collector, joinPath(path, "cwd"), "cwd"),
		}

		if enabled, ok := boolAt(values, collector, joinPath(path, "enabled"), "enabled"); ok && !enabled {
			server.Disabled = true
		}

		setImportedMCPServer(cfg, name, server, path, collector)
	}
}

func addOpenCodeMCPServers(cfg *Config, raw map[string]any, collector *diagnosticCollector) {
	servers, ok := mapAt(raw, collector, "mcp")
	if !ok {
		return
	}

	for _, name := range sortedMapKeys(servers) {
		path := joinPath("mcp", name)

		values, ok := servers[name].(map[string]any)
		if !ok {
			collector.warnf(path, "ignored MCP server: expected object, got %s", typeName(servers[name]))

			continue
		}

		warnUnsupportedKeys(values, openCodeMCPServerSchema, collector, path)

		transport := stringAt(values, collector, joinPath(path, "type"), "type")
		if transport != "" && !strings.EqualFold(transport, "local") {
			collector.warnf(path, "ignored MCP server: type %q is not supported; atteler runs local stdio servers only", transport)

			continue
		}

		command := stringListAt(values, collector, joinPath(path, "command"), "command")

		server := MCPServerConfig{
			Env: stringMapAt(values, collector, joinPath(path, "environment"), "environment"),
		}
		if len(command) > 0 {
			server.Command = command[0]
			server.Args = command[1:]
		}

		if enabled, ok := boolAt(values, collector, joinPath(path, "enabled"), "enabled"); ok && !enabled {
			server.Disabled = true
		}

		setImportedMCPServer(cfg, name, server, path, collector)
	}
}

func setImportedMCPServer(cfg *Config, name string, server MCPServerConfig, path string, collector *diagnosticCollector) {
	name = strings.TrimSpace(name)
	if name == "" {
		collector.warnf(path, "ignored MCP server: empty name")

		return
	}

	if strings.TrimSpace(server.Command) == "" {
		collector.warnf(path, "ignored MCP server: missing command")

		return
	}

	if cfg.MCP.Servers == nil {
		cfg.MCP.Servers = make(map[string]MCPServerConfig)
	}

	cfg.MCP.Servers[name] = cloneMCPServerConfig(server)
}

func stringListAt(raw map[string]any, collector *diagnosticCollector, path, key string) []string {
	value, ok := raw[key]
	if !ok || value == nil {
		return nil
	}

	items, ok := value.([]any)
	if !ok {
		collector.warnf(path, "ignored value: expected string list, got %s", typeName(value))

		return nil
	}

	out := make([]string, 0, len(items))
	for i, item := range items {
		text, ok := item.(string)
		if !ok {
			collector.warnf(fmt.Sprintf("%s[%d]", path, i), "ignored value: expected string, got %s", typeName(item))

			return nil
		}

		out = append(out, text)
	}

	return out
}

func stringMapAt(raw map[string]any, collector *diagnosticCollector, path, key string) map[string]string {
	value, ok := raw[key]
	if !ok || value == nil {
		return nil
	}

	items, ok := value.(map[string]any)
	if !ok {
		collector.warnf(path, "ignored value: expected string map, got %s", typeName(value))

		return nil
	}

	out := make(map[string]string, len(items))
	for name, item := range items {
		text, ok := item.(string)
		if !ok {
			collector.warnf(joinPath(path, name), "ignored value: expected string, got %s", typeName(item))

			continue
		}

		out[name] = text
	}

	return out
}
