package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestLoadFiles_MCPServersLayerByNameAndDisableReplacesEntry(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	global := filepath.Join(dir, "global.yaml")
	local := filepath.Join(dir, "local.yaml")

	require.NoError(t, os.WriteFile(global, []byte(`
mcp:
  servers:
    github:
      command: github-mcp
      args: ["--stdio"]
      env:
        GITHUB_TOKEN: secret-token
      cwd: /srv
    linear:
      command: linear-mcp
`), 0o600))
	require.NoError(t, os.WriteFile(local, []byte(`
mcp:
  servers:
    linear:
      disabled: true
    docs:
      command: docs-mcp
`), 0o600))

	cfg, _, origins, err := LoadFilesWithOrigins([]string{global, local})
	require.NoError(t, err)

	assert.Equal(t, map[string]MCPServerConfig{
		"github": {
			Command: "github-mcp",
			Args:    []string{"--stdio"},
			Env:     map[string]string{"GITHUB_TOKEN": "secret-token"},
			CWD:     "/srv",
		},
		"linear": {Disabled: true},
		"docs":   {Command: "docs-mcp"},
	}, cfg.MCP.Servers)

	require.Contains(t, origins, "mcp.servers.linear")
	assert.Len(t, origins["mcp.servers.linear"].Chain, 2)
}

func TestRedactedConfig_RedactsMCPServerEnvAndOrigins(t *testing.T) {
	t.Parallel()

	cfg := Config{MCP: MCPConfig{Servers: map[string]MCPServerConfig{
		"github": {Command: "github-mcp", Args: []string{"--token=abc123"}, Env: map[string]string{"GITHUB_TOKEN": "secret-token"}},
	}}}

	redacted := RedactedConfig(cfg)
	assert.Equal(t, map[string]string{"GITHUB_TOKEN": RedactedValue}, redacted.MCP.Servers["github"].Env)
	assert.NotContains(t, strings.Join(redacted.MCP.Servers["github"].Args, " "), "abc123")
	assert.Equal(t, "secret-token", cfg.MCP.Servers["github"].Env["GITHUB_TOKEN"], "redaction must not mutate the input")

	assert.Equal(t, RedactedValue, RedactOriginValue("mcp.servers.github", `{"env":{"GITHUB_TOKEN":"secret-token"}}`))
}

func TestInspectConfigNode_WarnsForUnknownMCPFields(t *testing.T) {
	t.Parallel()

	var root yaml.Node
	require.NoError(t, yaml.Unmarshal([]byte(`
version: 1
mcp:
  servers:
    github:
      command: github-mcp
      transport: http
  extra: true
`), &root))

	diagnostics := inspectConfigNode("config.yaml", root.Content[0])
	assertDiagnosticContains(t, diagnostics, "mcp.servers.github.transport")
	assertDiagnosticContains(t, diagnostics, "mcp.extra")

	for _, diagnostic := range diagnostics {
		assert.NotEqual(t, "mcp", diagnostic.Field, "mcp is a known top-level field")
	}
}

func TestParseClaudeConfig_ImportsUserAndNearestProjectMCPServers(t *testing.T) {
	t.Parallel()

	data := []byte(`{
  "mcpServers": {
    "github": {"command": "github-mcp", "args": ["--stdio"], "env": {"GITHUB_TOKEN": "t"}},
    "shared": {"command": "user-shared"},
    "remote": {"type": "http", "url": "https://mcp.example.com"}
  },
  "projects": {
    "/work/repo": {"mcpServers": {"shared": {"type": "stdio", "command": "project-shared"}}},
    "/other": {"mcpServers": {"other": {"command": "other-mcp"}}}
  }
}`)

	cfg, diagnostics := parseClaudeConfigForDirWithDiagnostics("claude.json", data, "/work/repo/sub/dir")

	assert.Equal(t, map[string]MCPServerConfig{
		"github": {Command: "github-mcp", Args: []string{"--stdio"}, Env: map[string]string{"GITHUB_TOKEN": "t"}},
		"shared": {Command: "project-shared"},
	}, cfg.MCP.Servers)
	assertDiagnosticContains(t, diagnostics, `mcpServers.remote: ignored MCP server: transport "http" is not supported`)

	for _, diagnostic := range diagnostics {
		assert.NotContains(t, diagnostic.String(), "projects: ignored unsupported field")
		assert.NotContains(t, diagnostic.String(), "mcpServers: ignored unsupported field")
	}
}

func TestParseCodexConfig_ImportsMCPServers(t *testing.T) {
	t.Parallel()

	data := []byte(`
model = "gpt-5"

[mcp_servers.docs]
command = "docs-mcp"
args = ["serve"]
env = { DOCS_TOKEN = "x" }
cwd = "/srv/docs"

[mcp_servers.off]
command = "off-mcp"
enabled = false

[mcp_servers.remote]
url = "https://mcp.example.com"
`)

	cfg, diagnostics := parseCodexConfigWithDiagnostics("config.toml", data)

	assert.Equal(t, map[string]MCPServerConfig{
		"docs": {Command: "docs-mcp", Args: []string{"serve"}, Env: map[string]string{"DOCS_TOKEN": "x"}, CWD: "/srv/docs"},
		"off":  {Command: "off-mcp", Disabled: true},
	}, cfg.MCP.Servers)
	assertDiagnosticContains(t, diagnostics, "mcp_servers.remote: ignored MCP server: streamable HTTP servers are not supported")
}

func TestParseOpencodeConfig_ImportsLocalMCPServers(t *testing.T) {
	t.Parallel()

	data := []byte(`{
  "mcp": {
    "fs": {"type": "local", "command": ["npx", "-y", "fs-mcp"], "environment": {"ROOT": "/tmp"}},
    "off": {"type": "local", "command": ["off-mcp"], "enabled": false},
    "web": {"type": "remote", "url": "https://mcp.example.com"},
    "empty": {"type": "local", "command": []}
  }
}`)

	cfg, diagnostics := parseOpencodeConfigWithDiagnostics(filepath.Join(t.TempDir(), "opencode.json"), data)

	assert.Equal(t, map[string]MCPServerConfig{
		"fs":  {Command: "npx", Args: []string{"-y", "fs-mcp"}, Env: map[string]string{"ROOT": "/tmp"}},
		"off": {Command: "off-mcp", Disabled: true},
	}, cfg.MCP.Servers)
	assertDiagnosticContains(t, diagnostics, `mcp.web: ignored MCP server: type "remote" is not supported`)
	assertDiagnosticContains(t, diagnostics, "mcp.empty: ignored MCP server: missing command")
}

func TestLoadHarnessDefaults_AttelerConfigOverridesImportedMCPServer(t *testing.T) {
	t.Parallel()

	imported := Config{MCP: MCPConfig{Servers: map[string]MCPServerConfig{"github": {Command: "imported"}}}}
	assert.False(t, imported.empty(), "a harness that only defines MCP servers is still imported")

	dst := Config{}
	origins := OriginMap{}
	mergeConfigFromSource(&dst, imported, newOriginRecorder(origins), originSource{kind: OriginHarnessImport, source: "claude.json"})
	mergeConfigFromSource(&dst, Config{MCP: MCPConfig{Servers: map[string]MCPServerConfig{"github": {Disabled: true}}}}, newOriginRecorder(origins), originSource{source: "config.yaml"})

	assert.Equal(t, MCPServerConfig{Disabled: true}, dst.MCP.Servers["github"])
}
