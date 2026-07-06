// Package sessionimport converts coding sessions recorded by other local
// coding tools, such as Claude Code and Codex, into atteler sessions so a
// conversation started elsewhere can resume in atteler. Importers read the
// external tool's on-disk transcript store directly and never write back to
// it; the converted session keeps the external session ID.
package sessionimport

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/session"
)

// Source identifies the external tool that recorded a session.
type Source string

// Supported external session sources.
const (
	SourceClaudeCode Source = "claude-code"
	SourceCodex      Source = "codex"
)

// Environment overrides for external tool storage locations.
const (
	// EnvClaudeConfigDir overrides the Claude Code configuration directory,
	// mirroring the variable Claude Code itself honors.
	EnvClaudeConfigDir = "CLAUDE_CONFIG_DIR"

	// EnvCodexHome overrides the Codex home directory, mirroring the
	// variable Codex itself honors.
	EnvCodexHome = "CODEX_HOME"
)

// blockTypeText is the content-block type both tools use for plain text.
const blockTypeText = "text"

// sourceAliases maps every accepted --session-type spelling to its source.
var sourceAliases = map[string]Source{
	"claude":      SourceClaudeCode,
	"claude-code": SourceClaudeCode,
	"codex":       SourceCodex,
}

// SupportedTypes returns every accepted session type spelling in sorted order.
func SupportedTypes() []string {
	types := make([]string, 0, len(sourceAliases))
	for alias := range sourceAliases {
		types = append(types, alias)
	}

	sort.Strings(types)

	return types
}

// NormalizeSource maps a user-supplied session type to a canonical Source. It
// accepts provider aliases such as "claude" for "claude-code".
func NormalizeSource(raw string) (Source, error) {
	source, ok := sourceAliases[strings.ToLower(strings.TrimSpace(raw))]
	if !ok {
		return "", fmt.Errorf("unsupported session type %q: supported types are %s", raw, strings.Join(SupportedTypes(), ", "))
	}

	return source, nil
}

// Importer locates and converts external tool sessions. The zero value
// resolves each tool's storage directory from the environment and the home
// directory, matching where the tools write by default.
type Importer struct {
	// ClaudeConfigDir is the Claude Code configuration directory holding
	// projects/<encoded-path>/<session-id>.jsonl transcripts. Defaults to
	// $CLAUDE_CONFIG_DIR or ~/.claude.
	ClaudeConfigDir string

	// CodexHome is the Codex home directory holding
	// sessions/<yyyy>/<mm>/<dd>/rollout-*-<session-id>.jsonl transcripts.
	// Defaults to $CODEX_HOME or ~/.codex.
	CodexHome string
}

// Import loads the external session recorded under sessionID by source and
// converts it into an atteler session that keeps the same ID.
func (i Importer) Import(sessionID string, source Source) (session.Session, error) {
	id := strings.TrimSpace(sessionID)
	if id == "" {
		return session.Session{}, errors.New("sessionimport: session ID is required")
	}

	if err := validateSessionID(id); err != nil {
		return session.Session{}, err
	}

	switch source {
	case SourceClaudeCode:
		return i.importClaudeCode(id)
	case SourceCodex:
		return i.importCodex(id)
	default:
		return session.Session{}, fmt.Errorf("unsupported session type %q: supported types are %s", string(source), strings.Join(SupportedTypes(), ", "))
	}
}

// validateSessionID rejects IDs that could escape the tool storage directory
// when joined into a file path. External session IDs are UUIDs, so anything
// beyond letters, digits, dashes, and underscores is suspicious.
func validateSessionID(id string) error {
	for _, r := range id {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_' {
			continue
		}

		return fmt.Errorf("sessionimport: invalid session ID %q: only letters, digits, dashes, and underscores are allowed", id)
	}

	return nil
}

// transcript accumulates converted messages plus metadata scraped from an
// external session file.
type transcript struct {
	createdAt time.Time
	updatedAt time.Time
	title     string
	messages  []llm.Message
}

// observeTimestamp widens the transcript's created/updated window with an
// RFC3339 timestamp scraped from a transcript line. Unparseable or empty
// values are ignored.
func (t *transcript) observeTimestamp(raw string) {
	if raw == "" {
		return
	}

	ts, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return
	}

	if t.createdAt.IsZero() || ts.Before(t.createdAt) {
		t.createdAt = ts
	}

	if ts.After(t.updatedAt) {
		t.updatedAt = ts
	}
}

// appendUserText appends a user message, dropping empty content.
func (t *transcript) appendUserText(text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}

	t.messages = append(t.messages, llm.Message{Role: llm.RoleUser, Content: text})
}

// appendAssistant appends an assistant message, merging it into the previous
// message when that one is also from the assistant. External tools record one
// transcript line per content block, so consecutive assistant lines belong to
// the same conversational turn.
func (t *transcript) appendAssistant(msg llm.Message) {
	msg.Content = strings.TrimSpace(msg.Content)
	if msg.Content == "" && len(msg.ToolCalls) == 0 {
		return
	}

	if n := len(t.messages); n > 0 && t.messages[n-1].Role == llm.RoleAssistant {
		last := &t.messages[n-1]
		if msg.Content != "" {
			if last.Content != "" {
				last.Content += "\n\n"
			}

			last.Content += msg.Content
		}

		last.ToolCalls = append(last.ToolCalls, msg.ToolCalls...)

		return
	}

	t.messages = append(t.messages, msg)
}

// appendToolResult appends a tool message mirroring how atteler's agent loop
// records tool outcomes.
func (t *transcript) appendToolResult(result llm.ToolResult) {
	if result.ToolCallID == "" && result.Content == "" {
		return
	}

	t.messages = append(t.messages, llm.Message{Role: llm.RoleTool, Content: result.Content, ToolResult: &result})
}

// toSession converts the accumulated transcript into an atteler session that
// keeps the external session ID and is tagged with its origin.
func (t *transcript) toSession(id string, source Source) (session.Session, error) {
	if len(t.messages) == 0 {
		return session.Session{}, errors.New("transcript contains no importable messages")
	}

	imported := session.New("", t.messages)
	imported.ID = id
	imported.Tags = []string{"imported:" + string(source)}

	imported.Title = t.title
	if imported.Title == "" {
		imported.Title = deriveTitle(firstUserContent(t.messages))
	}

	if !t.createdAt.IsZero() {
		imported.CreatedAt = t.createdAt
	}

	if !t.updatedAt.IsZero() {
		imported.UpdatedAt = t.updatedAt
	}

	return imported, nil
}

// firstUserContent returns the content of the first user message, if any.
func firstUserContent(messages []llm.Message) string {
	for _, msg := range messages {
		if msg.Role == llm.RoleUser {
			return msg.Content
		}
	}

	return ""
}

// deriveTitle turns free-form message text into a short single-line title.
func deriveTitle(text string) string {
	text = strings.TrimSpace(text)
	if idx := strings.IndexByte(text, '\n'); idx >= 0 {
		text = strings.TrimSpace(text[:idx])
	}

	const maxTitleRunes = 80

	runes := []rune(text)
	if len(runes) > maxTitleRunes {
		text = strings.TrimSpace(string(runes[:maxTitleRunes])) + "…"
	}

	return text
}

// forEachLine streams the non-empty lines of a JSONL file through fn. It uses
// a growing reader because tool transcripts routinely contain multi-megabyte
// lines that overflow bufio.Scanner's default token size.
func forEachLine(path string, fn func(lineNo int, data []byte) error) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("sessionimport: open %s: %w", path, err)
	}
	defer file.Close()

	reader := bufio.NewReader(file)
	lineNo := 0

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			lineNo++
		}

		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			if err := fn(lineNo, trimmed); err != nil {
				return err
			}
		}

		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}

			return fmt.Errorf("sessionimport: read %s: %w", path, readErr)
		}
	}
}
