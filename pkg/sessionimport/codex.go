package sessionimport

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/tommoulard/atteler/pkg/llm"
	"github.com/tommoulard/atteler/pkg/session"
)

// codexLine is one JSONL line of a Codex rollout file: a timestamped envelope
// around a typed payload.
type codexLine struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

// codexItemKind carries just enough of a response_item payload to route it.
type codexItemKind struct {
	Type string `json:"type"`
	Role string `json:"role"`
}

// codexMessageItem is a response_item payload of type "message".
type codexMessageItem struct {
	Role    string              `json:"role"`
	Content []codexContentBlock `json:"content"`
}

// codexContentBlock is one entry of a Codex message content array.
type codexContentBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// codexFunctionCallItem is a response_item payload of type "function_call".
type codexFunctionCallItem struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	CallID    string `json:"call_id"`
}

// codexFunctionCallOutputItem is a response_item payload of type
// "function_call_output". Output is usually a string but has historically
// also been an object with an "output" field.
type codexFunctionCallOutputItem struct {
	CallID string          `json:"call_id"`
	Output json.RawMessage `json:"output"`
}

// importCodex locates and converts a Codex rollout transcript.
func (i Importer) importCodex(id string) (session.Session, error) {
	sessionsDir, err := i.codexSessionsDir()
	if err != nil {
		return session.Session{}, err
	}

	path, err := findCodexSessionFile(sessionsDir, id)
	if err != nil {
		return session.Session{}, err
	}

	parsed, err := parseCodexSession(path)
	if err != nil {
		return session.Session{}, err
	}

	imported, err := parsed.toSession(id, SourceCodex)
	if err != nil {
		return session.Session{}, fmt.Errorf("sessionimport: Codex session %s: %w", path, err)
	}

	return imported, nil
}

// codexSessionsDir resolves the directory holding Codex rollout files.
func (i Importer) codexSessionsDir() (string, error) {
	home := i.CodexHome
	if home == "" {
		home = os.Getenv(EnvCodexHome)
	}

	if home == "" {
		userHome, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("sessionimport: resolve home directory: %w", err)
		}

		home = filepath.Join(userHome, ".codex")
	}

	return filepath.Join(home, "sessions"), nil
}

// findCodexSessionFile walks the date-bucketed rollout tree for a file named
// rollout-<timestamp>-<id>.jsonl.
func findCodexSessionFile(sessionsDir, id string) (string, error) {
	suffix := "-" + id + ".jsonl"

	var matches []string

	walkErr := filepath.WalkDir(sessionsDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if entry.IsDir() {
			return nil
		}

		name := entry.Name()
		if strings.HasPrefix(name, "rollout-") && strings.HasSuffix(name, suffix) {
			matches = append(matches, path)
		}

		return nil
	})
	if walkErr != nil {
		if errors.Is(walkErr, os.ErrNotExist) {
			return "", fmt.Errorf("sessionimport: no Codex session store at %s: %w", sessionsDir, walkErr)
		}

		return "", fmt.Errorf("sessionimport: scan %s: %w", sessionsDir, walkErr)
	}

	if len(matches) == 0 {
		return "", fmt.Errorf("sessionimport: Codex session %q not found under %s", id, sessionsDir)
	}

	sort.Strings(matches)

	return matches[0], nil
}

// parseCodexSession converts a Codex rollout JSONL file into a transcript of
// atteler messages. Only response_item lines carry conversation content;
// event_msg lines duplicate them and turn_context/session_meta lines carry
// runtime metadata.
func parseCodexSession(path string) (transcript, error) {
	var result transcript

	err := forEachLine(path, func(lineNo int, data []byte) error {
		var line codexLine
		if err := json.Unmarshal(data, &line); err != nil {
			return fmt.Errorf("sessionimport: parse %s line %d: %w", path, lineNo, err)
		}

		result.observeTimestamp(line.Timestamp)

		if line.Type != "response_item" {
			return nil
		}

		if err := appendCodexResponseItem(&result, line.Payload); err != nil {
			return fmt.Errorf("sessionimport: parse %s line %d: %w", path, lineNo, err)
		}

		return nil
	})
	if err != nil {
		return transcript{}, err
	}

	return result, nil
}

// appendCodexResponseItem routes one response_item payload; unknown payload
// types (reasoning, web_search_call, ...) are skipped.
func appendCodexResponseItem(t *transcript, payload json.RawMessage) error {
	if len(payload) == 0 {
		return nil
	}

	var kind codexItemKind
	if err := json.Unmarshal(payload, &kind); err != nil {
		return fmt.Errorf("decode response item: %w", err)
	}

	switch kind.Type {
	case "message":
		return appendCodexMessage(t, payload)
	case "function_call":
		return appendCodexFunctionCall(t, payload)
	case "function_call_output":
		return appendCodexFunctionCallOutput(t, payload)
	default:
		return nil
	}
}

// appendCodexMessage converts a user or assistant message item. Developer and
// system messages carry injected harness instructions and are skipped.
func appendCodexMessage(t *transcript, payload json.RawMessage) error {
	var item codexMessageItem
	if err := json.Unmarshal(payload, &item); err != nil {
		return fmt.Errorf("decode message item: %w", err)
	}

	text := joinCodexContent(item.Content)

	switch item.Role {
	case "user":
		if !isCodexInjectedContext(text) {
			t.appendUserText(text)
		}
	case "assistant":
		t.appendAssistant(llm.Message{Role: llm.RoleAssistant, Content: text})
	}

	return nil
}

// appendCodexFunctionCall converts a tool invocation into an assistant tool
// call, merging it into the assistant text that preceded it in the same turn.
func appendCodexFunctionCall(t *transcript, payload json.RawMessage) error {
	var item codexFunctionCallItem
	if err := json.Unmarshal(payload, &item); err != nil {
		return fmt.Errorf("decode function call: %w", err)
	}

	t.appendAssistant(llm.Message{
		Role:      llm.RoleAssistant,
		ToolCalls: []llm.ToolCall{{ID: item.CallID, Name: item.Name, Input: codexCallInput(item.Arguments)}},
	})

	return nil
}

// appendCodexFunctionCallOutput converts a tool outcome into a tool message.
func appendCodexFunctionCallOutput(t *transcript, payload json.RawMessage) error {
	var item codexFunctionCallOutputItem
	if err := json.Unmarshal(payload, &item); err != nil {
		return fmt.Errorf("decode function call output: %w", err)
	}

	t.appendToolResult(llm.ToolResult{ToolCallID: item.CallID, Content: codexOutputText(item.Output)})

	return nil
}

// joinCodexContent concatenates the text-bearing blocks of a message item.
func joinCodexContent(blocks []codexContentBlock) string {
	parts := make([]string, 0, len(blocks))

	for _, block := range blocks {
		switch block.Type {
		case "input_text", "output_text", blockTypeText:
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
	}

	return strings.Join(parts, "\n\n")
}

// codexCallInput parses the JSON-encoded arguments of a function call. When
// the arguments are not a JSON object, the raw string is preserved under an
// "arguments" key so nothing is lost.
func codexCallInput(arguments string) map[string]any {
	if strings.TrimSpace(arguments) == "" {
		return nil
	}

	var input map[string]any
	if err := json.Unmarshal([]byte(arguments), &input); err == nil {
		return input
	}

	return map[string]any{"arguments": arguments}
}

// codexOutputText renders a function call output that is either a plain
// string or an object carrying an "output" field.
func codexOutputText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}

	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}

	var wrapped struct {
		Output string `json:"output"`
	}

	if err := json.Unmarshal(raw, &wrapped); err == nil && wrapped.Output != "" {
		return wrapped.Output
	}

	return string(raw)
}

// isCodexInjectedContext reports whether user text is harness-injected
// context (environment description, AGENTS.md instructions, permissions)
// rather than something the user typed.
func isCodexInjectedContext(text string) bool {
	trimmed := strings.TrimSpace(text)

	return strings.HasPrefix(trimmed, "<environment_context>") ||
		strings.HasPrefix(trimmed, "<user_instructions>") ||
		strings.HasPrefix(trimmed, "<permissions") ||
		strings.HasPrefix(trimmed, "<turn_context>")
}
