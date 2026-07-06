package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/session"
)

func writeClaudeCodeFixtureSession(t *testing.T, configDir, id string) {
	t.Helper()

	path := filepath.Join(configDir, "projects", "-tmp-project", id+".jsonl")
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))

	lines := []string{
		`{"type":"user","message":{"role":"user","content":"Fix the login bug"},"timestamp":"2026-07-01T10:00:00.000Z"}`,
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"On it."}]},"timestamp":"2026-07-01T10:00:05.000Z"}`,
		`{"type":"ai-title","aiTitle":"Fix login bug"}`,
	}
	require.NoError(t, os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600))
}

func TestImportExternalSession_UnsupportedTypeListsSupported(t *testing.T) {
	t.Parallel()

	store := session.NewStore(t.TempDir())
	opts := cliOptions{sessionRef: "6e3deea1-6c98-4fac-97f5-e822fb5055c7", sessionType: "cursor"}

	err := importExternalSession(t.Context(), opts, store)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `unsupported session type "cursor"`)
	assert.Contains(t, err.Error(), "claude, claude-code, codex")
}

func TestImportExternalSession_RequiresSessionRef(t *testing.T) {
	t.Parallel()

	store := session.NewStore(t.TempDir())
	opts := cliOptions{sessionType: "claude"}

	err := importExternalSession(t.Context(), opts, store)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--session-type requires the external session ID")
}

func TestImportExternalSession_ImportsClaudeCodeIntoStore(t *testing.T) {
	const id = "6e3deea1-6c98-4fac-97f5-e822fb5055c7"

	configDir := t.TempDir()
	writeClaudeCodeFixtureSession(t, configDir, id)
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)

	store := session.NewStore(t.TempDir())
	opts := cliOptions{sessionRef: id, sessionType: "claude"}

	require.NoError(t, importExternalSession(t.Context(), opts, store))

	imported, err := store.Load(id)
	require.NoError(t, err)
	assert.Equal(t, id, imported.ID)
	assert.Equal(t, "Fix login bug", imported.Title)
	assert.Equal(t, []string{"imported:claude-code"}, imported.Tags)
	require.Len(t, imported.Messages, 2)
	assert.Equal(t, llm.RoleUser, imported.Messages[0].Role)
	assert.Equal(t, "Fix the login bug", imported.Messages[0].Content)
}

func TestImportExternalSession_MissingExternalSessionFailsClearly(t *testing.T) {
	configDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "projects"), 0o750))
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)

	store := session.NewStore(t.TempDir())
	opts := cliOptions{sessionRef: "6e3deea1-6c98-4fac-97f5-e822fb5055c7", sessionType: "claude-code"}

	err := importExternalSession(t.Context(), opts, store)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
	assert.Contains(t, err.Error(), "6e3deea1-6c98-4fac-97f5-e822fb5055c7")
}

func TestImportExternalSession_SkipsWhenAlreadyImported(t *testing.T) {
	t.Parallel()

	const id = "6e3deea1-6c98-4fac-97f5-e822fb5055c7"

	store := session.NewStore(t.TempDir())
	existing := session.New("", []llm.Message{{Role: llm.RoleUser, Content: "continued in atteler"}})
	existing.ID = id
	require.NoError(t, store.Save(existing))

	// No external store is configured; the import must short-circuit on the
	// already-saved session instead of consulting the external source.
	opts := cliOptions{sessionRef: id, sessionType: "claude"}
	require.NoError(t, importExternalSession(t.Context(), opts, store))

	loaded, err := store.Load(id)
	require.NoError(t, err)
	require.Len(t, loaded.Messages, 1)
	assert.Equal(t, "continued in atteler", loaded.Messages[0].Content)
}

func TestLoadRequestedSession_ImportsExternalSessionForResume(t *testing.T) {
	const id = "6e3deea1-6c98-4fac-97f5-e822fb5055c7"

	configDir := t.TempDir()
	writeClaudeCodeFixtureSession(t, configDir, id)
	t.Setenv("CLAUDE_CONFIG_DIR", configDir)

	store := session.NewStore(t.TempDir())
	opts := cliOptions{sessionRef: id, sessionType: "claude"}
	state := selectionState{sessionState: session.New("", nil)}

	require.NoError(t, loadRequestedSession(t.Context(), opts, store, &state))

	assert.Equal(t, id, state.sessionState.ID)
	require.Len(t, state.sessionState.Messages, 2)
	assert.Equal(t, "Fix the login bug", state.sessionState.Messages[0].Content)
}
