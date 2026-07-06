package sessionimport

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tommoulard/atteler/pkg/llm"
)

func writeTranscriptFile(t *testing.T, path string, lines []string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
}

func TestNormalizeSource_AcceptsAliases(t *testing.T) {
	t.Parallel()

	cases := map[string]Source{
		"claude":       SourceClaudeCode,
		"claude-code":  SourceClaudeCode,
		"Claude-Code":  SourceClaudeCode,
		"codex":        SourceCodex,
		" CODEX ":      SourceCodex,
		"\tclaude\n":   SourceClaudeCode,
		"CLAUDE":       SourceClaudeCode,
		"Codex":        SourceCodex,
		"claude-code ": SourceClaudeCode,
	}

	for raw, want := range cases {
		source, err := NormalizeSource(raw)
		require.NoError(t, err, "alias %q", raw)
		assert.Equal(t, want, source, "alias %q", raw)
	}
}

func TestNormalizeSource_UnsupportedListsSupportedTypes(t *testing.T) {
	t.Parallel()

	_, err := NormalizeSource("cursor")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unsupported session type "cursor"`)
	assert.Contains(t, err.Error(), "claude, claude-code, codex")
}

func TestImporter_Import_RejectsEmptyAndInvalidIDs(t *testing.T) {
	t.Parallel()

	importer := Importer{ClaudeConfigDir: t.TempDir(), CodexHome: t.TempDir()}

	_, err := importer.Import("  ", SourceClaudeCode)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "session ID is required")

	_, err = importer.Import("../escape", SourceClaudeCode)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid session ID")
}

func TestImporter_Import_UnsupportedSourceListsSupportedTypes(t *testing.T) {
	t.Parallel()

	importer := Importer{ClaudeConfigDir: t.TempDir(), CodexHome: t.TempDir()}

	_, err := importer.Import("6e3deea1-6c98-4fac-97f5-e822fb5055c7", Source("cursor"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported session type")
	assert.Contains(t, err.Error(), "claude, claude-code, codex")
}

func TestImporter_Import_ClaudeCodeSession(t *testing.T) {
	t.Parallel()

	const id = "6e3deea1-6c98-4fac-97f5-e822fb5055c7"

	configDir := t.TempDir()
	writeTranscriptFile(t, filepath.Join(configDir, "projects", "-tmp-project", id+".jsonl"), []string{
		`{"type":"file-history-snapshot","messageId":"m1"}`,
		`{"type":"user","message":{"role":"user","content":"Fix the login bug"},"timestamp":"2026-07-01T10:00:00.000Z","sessionId":"` + id + `"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"thinking","thinking":"opaque"}]},"timestamp":"2026-07-01T10:00:05.000Z"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Let me run the tests."}]},"timestamp":"2026-07-01T10:00:06.000Z"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Bash","input":{"command":"go test ./..."}}]},"timestamp":"2026-07-01T10:00:07.000Z"}`,
		`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"FAIL: TestLogin"}],"is_error":true}]},"timestamp":"2026-07-01T10:00:09.000Z"}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"meta noise"}}`,
		`{"type":"user","isSidechain":true,"message":{"role":"user","content":"sidechain noise"}}`,
		`{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"text","text":"sidechain reply"}]}}`,
		`{"type":"user","message":{"role":"user","content":"<command-name>/clear</command-name>"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"The login test fails on empty passwords."}]},"timestamp":"2026-07-01T10:00:10.000Z"}`,
		`{"type":"ai-title","aiTitle":"Fix login bug","sessionId":"` + id + `"}`,
	})

	imported, err := Importer{ClaudeConfigDir: configDir}.Import(id, SourceClaudeCode)
	require.NoError(t, err)

	assert.Equal(t, id, imported.ID)
	assert.Equal(t, "Fix login bug", imported.Title)
	assert.Equal(t, []string{"imported:claude-code"}, imported.Tags)
	assert.Equal(t, time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC), imported.CreatedAt)
	assert.Equal(t, time.Date(2026, 7, 1, 10, 0, 10, 0, time.UTC), imported.UpdatedAt)

	require.Len(t, imported.Messages, 4)

	assert.Equal(t, llm.Message{Role: llm.RoleUser, Content: "Fix the login bug"}, imported.Messages[0])

	assistant := imported.Messages[1]
	assert.Equal(t, llm.RoleAssistant, assistant.Role)
	assert.Equal(t, "Let me run the tests.", assistant.Content)
	require.Len(t, assistant.ToolCalls, 1)
	assert.Equal(t, "toolu_1", assistant.ToolCalls[0].ID)
	assert.Equal(t, "Bash", assistant.ToolCalls[0].Name)
	assert.Equal(t, map[string]any{"command": "go test ./..."}, assistant.ToolCalls[0].Input)

	toolMsg := imported.Messages[2]
	assert.Equal(t, llm.RoleTool, toolMsg.Role)
	require.NotNil(t, toolMsg.ToolResult)
	assert.Equal(t, "toolu_1", toolMsg.ToolResult.ToolCallID)
	assert.Equal(t, "FAIL: TestLogin", toolMsg.ToolResult.Content)
	assert.True(t, toolMsg.ToolResult.IsError)

	assert.Equal(t, llm.RoleAssistant, imported.Messages[3].Role)
	assert.Equal(t, "The login test fails on empty passwords.", imported.Messages[3].Content)
}

func TestImporter_Import_ClaudeCodeTitleFallsBackToFirstPrompt(t *testing.T) {
	t.Parallel()

	const id = "0f8f1c2d-0000-4000-8000-000000000001"

	configDir := t.TempDir()
	writeTranscriptFile(t, filepath.Join(configDir, "projects", "-tmp-project", id+".jsonl"), []string{
		`{"type":"user","message":{"role":"user","content":"Rename the config loader\nand update callers"}}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Done."}]}}`,
	})

	imported, err := Importer{ClaudeConfigDir: configDir}.Import(id, SourceClaudeCode)
	require.NoError(t, err)
	assert.Equal(t, "Rename the config loader", imported.Title)
}

func TestImporter_Import_ClaudeCodeNotFound(t *testing.T) {
	t.Parallel()

	configDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "projects", "-some-project"), 0o750))

	_, err := Importer{ClaudeConfigDir: configDir}.Import("6e3deea1-6c98-4fac-97f5-e822fb5055c7", SourceClaudeCode)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "6e3deea1-6c98-4fac-97f5-e822fb5055c7")
	assert.Contains(t, err.Error(), "not found")
	assert.Contains(t, err.Error(), filepath.Join(configDir, "projects"))
}

func TestImporter_Import_ClaudeCodeMissingStore(t *testing.T) {
	t.Parallel()

	configDir := filepath.Join(t.TempDir(), "does-not-exist")

	_, err := Importer{ClaudeConfigDir: configDir}.Import("6e3deea1-6c98-4fac-97f5-e822fb5055c7", SourceClaudeCode)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no Claude Code session store")
}

func TestImporter_Import_ClaudeCodeMalformedLine(t *testing.T) {
	t.Parallel()

	const id = "0f8f1c2d-0000-4000-8000-000000000002"

	configDir := t.TempDir()
	writeTranscriptFile(t, filepath.Join(configDir, "projects", "-tmp-project", id+".jsonl"), []string{
		`{"type":"user","message":{"role":"user","content":"hello"}}`,
		`{not json`,
	})

	_, err := Importer{ClaudeConfigDir: configDir}.Import(id, SourceClaudeCode)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "line 2")
}

func TestImporter_Import_ClaudeCodeWithoutMessages(t *testing.T) {
	t.Parallel()

	const id = "0f8f1c2d-0000-4000-8000-000000000003"

	configDir := t.TempDir()
	writeTranscriptFile(t, filepath.Join(configDir, "projects", "-tmp-project", id+".jsonl"), []string{
		`{"type":"file-history-snapshot","messageId":"m1"}`,
		`{"type":"user","isMeta":true,"message":{"role":"user","content":"meta only"}}`,
	})

	_, err := Importer{ClaudeConfigDir: configDir}.Import(id, SourceClaudeCode)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no importable messages")
}

func TestImporter_Import_CodexSession(t *testing.T) {
	t.Parallel()

	const id = "019cd7cf-6c7b-79f1-b1fa-8e7a4acc7767"

	codexHome := t.TempDir()
	rollout := filepath.Join(codexHome, "sessions", "2026", "07", "01", "rollout-2026-07-01T10-00-00-"+id+".jsonl")
	writeTranscriptFile(t, rollout, []string{
		`{"timestamp":"2026-07-01T10:00:00.000Z","type":"session_meta","payload":{"id":"` + id + `","cwd":"/tmp/project"}}`,
		`{"timestamp":"2026-07-01T10:00:01.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"<environment_context>\n  <cwd>/tmp/project</cwd>\n</environment_context>"}]}}`,
		`{"timestamp":"2026-07-01T10:00:01.200Z","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"<permissions instructions>sandbox rules</permissions instructions>"}]}}`,
		`{"timestamp":"2026-07-01T10:00:02.000Z","type":"event_msg","payload":{"type":"user_message","message":"add a health endpoint"}}`,
		`{"timestamp":"2026-07-01T10:00:02.000Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"add a health endpoint"}]}}`,
		`{"timestamp":"2026-07-01T10:00:03.000Z","type":"response_item","payload":{"type":"reasoning","summary":[],"content":null,"encrypted_content":"opaque"}}`,
		`{"timestamp":"2026-07-01T10:00:04.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Checking the router first."}]}}`,
		`{"timestamp":"2026-07-01T10:00:05.000Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","arguments":"{\"cmd\":\"ls\"}","call_id":"call_1"}}`,
		`{"timestamp":"2026-07-01T10:00:06.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_1","output":"main.go\nrouter.go"}}`,
		`{"timestamp":"2026-07-01T10:00:07.000Z","type":"response_item","payload":{"type":"function_call","name":"apply_patch","arguments":"not-json","call_id":"call_2"}}`,
		`{"timestamp":"2026-07-01T10:00:08.000Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call_2","output":{"output":"patched","metadata":{"exit_code":0}}}}`,
		`{"timestamp":"2026-07-01T10:00:09.000Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Added the endpoint."}]}}`,
		`{"timestamp":"2026-07-01T10:00:10.000Z","type":"turn_context","payload":{"cwd":"/tmp/project"}}`,
	})

	imported, err := Importer{CodexHome: codexHome}.Import(id, SourceCodex)
	require.NoError(t, err)

	assert.Equal(t, id, imported.ID)
	assert.Equal(t, "add a health endpoint", imported.Title)
	assert.Equal(t, []string{"imported:codex"}, imported.Tags)
	assert.Equal(t, time.Date(2026, 7, 1, 10, 0, 0, 0, time.UTC), imported.CreatedAt)
	assert.Equal(t, time.Date(2026, 7, 1, 10, 0, 10, 0, time.UTC), imported.UpdatedAt)

	require.Len(t, imported.Messages, 6)

	assert.Equal(t, llm.Message{Role: llm.RoleUser, Content: "add a health endpoint"}, imported.Messages[0])

	assistant := imported.Messages[1]
	assert.Equal(t, llm.RoleAssistant, assistant.Role)
	assert.Equal(t, "Checking the router first.", assistant.Content)
	require.Len(t, assistant.ToolCalls, 1)
	assert.Equal(t, "call_1", assistant.ToolCalls[0].ID)
	assert.Equal(t, "exec_command", assistant.ToolCalls[0].Name)
	assert.Equal(t, map[string]any{"cmd": "ls"}, assistant.ToolCalls[0].Input)

	firstResult := imported.Messages[2]
	assert.Equal(t, llm.RoleTool, firstResult.Role)
	require.NotNil(t, firstResult.ToolResult)
	assert.Equal(t, "call_1", firstResult.ToolResult.ToolCallID)
	assert.Equal(t, "main.go\nrouter.go", firstResult.ToolResult.Content)

	secondCall := imported.Messages[3]
	assert.Equal(t, llm.RoleAssistant, secondCall.Role)
	require.Len(t, secondCall.ToolCalls, 1)
	assert.Equal(t, "call_2", secondCall.ToolCalls[0].ID)
	assert.Equal(t, map[string]any{"arguments": "not-json"}, secondCall.ToolCalls[0].Input)

	secondResult := imported.Messages[4]
	assert.Equal(t, llm.RoleTool, secondResult.Role)
	require.NotNil(t, secondResult.ToolResult)
	assert.Equal(t, "patched", secondResult.ToolResult.Content)

	assert.Equal(t, llm.RoleAssistant, imported.Messages[5].Role)
	assert.Equal(t, "Added the endpoint.", imported.Messages[5].Content)
}

func TestImporter_Import_CodexNotFound(t *testing.T) {
	t.Parallel()

	codexHome := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(codexHome, "sessions", "2026", "07", "01"), 0o750))

	_, err := Importer{CodexHome: codexHome}.Import("019cd7cf-6c7b-79f1-b1fa-8e7a4acc7767", SourceCodex)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "019cd7cf-6c7b-79f1-b1fa-8e7a4acc7767")
	assert.Contains(t, err.Error(), "not found")
	assert.Contains(t, err.Error(), filepath.Join(codexHome, "sessions"))
}

func TestImporter_Import_CodexMissingStore(t *testing.T) {
	t.Parallel()

	codexHome := filepath.Join(t.TempDir(), "does-not-exist")

	_, err := Importer{CodexHome: codexHome}.Import("019cd7cf-6c7b-79f1-b1fa-8e7a4acc7767", SourceCodex)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no Codex session store")
}

func TestTranscript_AppendAssistantMergesConsecutiveTurns(t *testing.T) {
	t.Parallel()

	var tr transcript

	tr.appendUserText("hello")
	tr.appendAssistant(llm.Message{Role: llm.RoleAssistant, Content: "part one"})
	tr.appendAssistant(llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "t1", Name: "Bash"}}})
	tr.appendToolResult(llm.ToolResult{ToolCallID: "t1", Content: "ok"})
	tr.appendAssistant(llm.Message{Role: llm.RoleAssistant, Content: "part two"})

	require.Len(t, tr.messages, 4)
	assert.Equal(t, "part one", tr.messages[1].Content)
	require.Len(t, tr.messages[1].ToolCalls, 1)
	assert.Equal(t, "part two", tr.messages[3].Content)
}

func TestDeriveTitle_TruncatesAndSingleLines(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "first line", deriveTitle("  first line\nsecond line  "))
	assert.Empty(t, deriveTitle("   "))

	long := strings.Repeat("a", 200)
	title := deriveTitle(long)
	assert.Equal(t, strings.Repeat("a", 80)+"…", title)
}
