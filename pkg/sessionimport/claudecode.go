package sessionimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/session"
)

// claudeCodeLine is one JSONL line of a Claude Code project transcript.
// Claude Code appends one line per lifecycle event; only user/assistant
// message lines and title metadata matter for import.
type claudeCodeLine struct {
	Type        string          `json:"type"`
	Summary     string          `json:"summary"`
	AITitle     string          `json:"aiTitle"`
	Timestamp   string          `json:"timestamp"`
	Message     json.RawMessage `json:"message"`
	IsMeta      bool            `json:"isMeta"`
	IsSidechain bool            `json:"isSidechain"`
}

// claudeCodeMessage is the API-shaped message embedded in a transcript line.
// Content is either a plain string or an array of content blocks.
type claudeCodeMessage struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"`
}

// claudeCodeContentBlock is one entry of an array-shaped message content.
type claudeCodeContentBlock struct {
	Input     map[string]any  `json:"input"`
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
}

// importClaudeCode locates and converts a Claude Code session transcript.
func (i Importer) importClaudeCode(id string) (session.Session, error) {
	projectsDir, err := i.claudeProjectsDir()
	if err != nil {
		return session.Session{}, err
	}

	path, err := findClaudeCodeSessionFile(projectsDir, id)
	if err != nil {
		return session.Session{}, err
	}

	parsed, err := parseClaudeCodeSession(path)
	if err != nil {
		return session.Session{}, err
	}

	imported, err := parsed.toSession(id, SourceClaudeCode)
	if err != nil {
		return session.Session{}, fmt.Errorf("sessionimport: Claude Code session %s: %w", path, err)
	}

	return imported, nil
}

// claudeProjectsDir resolves the directory holding per-project Claude Code
// transcripts.
func (i Importer) claudeProjectsDir() (string, error) {
	configDir := i.ClaudeConfigDir
	if configDir == "" {
		configDir = os.Getenv(EnvClaudeConfigDir)
	}

	if configDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("sessionimport: resolve home directory: %w", err)
		}

		configDir = filepath.Join(home, ".claude")
	}

	return filepath.Join(configDir, "projects"), nil
}

// findClaudeCodeSessionFile scans every project directory for <id>.jsonl.
// Claude Code buckets transcripts by an encoded project path that cannot be
// reconstructed reliably from the session ID alone, so the scan checks each
// bucket; session IDs are UUIDs, so at most one bucket matches in practice.
func findClaudeCodeSessionFile(projectsDir, id string) (string, error) {
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("sessionimport: no Claude Code session store at %s: %w", projectsDir, err)
		}

		return "", fmt.Errorf("sessionimport: read %s: %w", projectsDir, err)
	}

	var matches []string

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		candidate := filepath.Join(projectsDir, entry.Name(), id+".jsonl")
		if _, statErr := os.Stat(candidate); statErr == nil {
			matches = append(matches, candidate)
		}
	}

	if len(matches) == 0 {
		return "", fmt.Errorf("sessionimport: Claude Code session %q not found under %s (searched %d project directories)", id, projectsDir, len(entries))
	}

	sort.Strings(matches)

	return matches[0], nil
}

// parseClaudeCodeSession converts a Claude Code JSONL transcript into a
// transcript of atteler messages.
func parseClaudeCodeSession(path string) (transcript, error) {
	var (
		result       transcript
		summaryTitle string
		aiTitle      string
	)

	err := forEachLine(path, func(lineNo int, data []byte) error {
		var line claudeCodeLine
		if err := json.Unmarshal(data, &line); err != nil {
			return fmt.Errorf("sessionimport: parse %s line %d: %w", path, lineNo, err)
		}

		result.observeTimestamp(line.Timestamp)

		switch line.Type {
		case "summary":
			summaryTitle = line.Summary
		case "ai-title":
			aiTitle = line.AITitle
		case "user":
			if line.IsMeta || line.IsSidechain {
				return nil
			}

			if err := appendClaudeCodeUser(&result, line.Message); err != nil {
				return fmt.Errorf("sessionimport: parse %s line %d: %w", path, lineNo, err)
			}
		case "assistant":
			if line.IsSidechain {
				return nil
			}

			if err := appendClaudeCodeAssistant(&result, line.Message); err != nil {
				return fmt.Errorf("sessionimport: parse %s line %d: %w", path, lineNo, err)
			}
		}

		return nil
	})
	if err != nil {
		return transcript{}, err
	}

	if aiTitle != "" {
		result.title = aiTitle
	} else {
		result.title = summaryTitle
	}

	return result, nil
}

// appendClaudeCodeUser converts one user transcript line. String content is a
// typed prompt; array content interleaves text and tool_result blocks.
func appendClaudeCodeUser(t *transcript, raw json.RawMessage) error {
	msg, blocks, err := decodeClaudeCodeMessage(raw)
	if err != nil || msg == nil {
		return err
	}

	var text string
	if unmarshalErr := json.Unmarshal(msg.Content, &text); unmarshalErr == nil {
		if !isClaudeCodeLocalCommandText(text) {
			t.appendUserText(text)
		}

		return nil
	}

	var textParts []string

	for _, block := range blocks {
		switch block.Type {
		case blockTypeText:
			if !isClaudeCodeLocalCommandText(block.Text) {
				textParts = append(textParts, block.Text)
			}
		case "tool_result":
			t.appendToolResult(llm.ToolResult{
				ToolCallID: block.ToolUseID,
				Content:    flattenClaudeCodeBlockContent(block.Content),
				IsError:    block.IsError,
			})
		}
	}

	t.appendUserText(strings.Join(textParts, "\n\n"))

	return nil
}

// appendClaudeCodeAssistant converts one assistant transcript line into text
// and tool calls; thinking blocks are dropped because they are opaque to
// other providers.
func appendClaudeCodeAssistant(t *transcript, raw json.RawMessage) error {
	msg, blocks, err := decodeClaudeCodeMessage(raw)
	if err != nil || msg == nil {
		return err
	}

	var (
		textParts []string
		toolCalls []llm.ToolCall
	)

	for _, block := range blocks {
		switch block.Type {
		case blockTypeText:
			if block.Text != "" {
				textParts = append(textParts, block.Text)
			}
		case "tool_use":
			toolCalls = append(toolCalls, llm.ToolCall{ID: block.ID, Name: block.Name, Input: block.Input})
		}
	}

	t.appendAssistant(llm.Message{
		Role:      llm.RoleAssistant,
		Content:   strings.Join(textParts, "\n\n"),
		ToolCalls: toolCalls,
	})

	return nil
}

// decodeClaudeCodeMessage unwraps the embedded message and, when its content
// is array-shaped, the content blocks. A nil message means the line carries
// nothing importable.
func decodeClaudeCodeMessage(raw json.RawMessage) (*claudeCodeMessage, []claudeCodeContentBlock, error) {
	if len(raw) == 0 {
		return nil, nil, nil
	}

	var msg claudeCodeMessage
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, nil, fmt.Errorf("decode message: %w", err)
	}

	if len(msg.Content) == 0 {
		return nil, nil, nil
	}

	var blocks []claudeCodeContentBlock
	if err := json.Unmarshal(msg.Content, &blocks); err != nil {
		blocks = nil
	}

	return &msg, blocks, nil
}

// flattenClaudeCodeBlockContent renders tool_result content, which is either
// a plain string or an array of text blocks.
func flattenClaudeCodeBlockContent(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}

	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}

	var blocks []claudeCodeContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return ""
	}

	parts := make([]string, 0, len(blocks))

	for _, block := range blocks {
		if block.Type == blockTypeText && block.Text != "" {
			parts = append(parts, block.Text)
		}
	}

	return strings.Join(parts, "\n\n")
}

// isClaudeCodeLocalCommandText reports whether user text is a local slash
// command echo rather than a prompt sent to the model.
func isClaudeCodeLocalCommandText(text string) bool {
	trimmed := strings.TrimSpace(text)

	return strings.HasPrefix(trimmed, "<command-name>") ||
		strings.HasPrefix(trimmed, "<command-message>") ||
		strings.HasPrefix(trimmed, "<local-command-stdout>") ||
		strings.HasPrefix(trimmed, "<local-command-stderr>")
}
