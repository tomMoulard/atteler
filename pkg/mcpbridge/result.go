package mcpbridge

import (
	"encoding/json"
	"fmt"
	"strings"
)

const emptyResultContent = "(MCP tool returned no content)"

// callToolResult is the MCP tools/call result shape.
type callToolResult struct {
	StructuredContent any              `json:"structuredContent"`
	Content           []map[string]any `json:"content"`
	IsError           bool             `json:"isError"`
}

// resultContent converts a tools/call result into the text the model reads
// and reports whether the server flagged the result as a tool error. Text
// parts are kept verbatim; binary parts (image, audio) are summarized because
// tool results are text-only; resources keep their text or URI. When the
// server returns only structured content, it is passed through as JSON.
func resultContent(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return emptyResultContent, false
	}

	var result callToolResult
	if err := json.Unmarshal(raw, &result); err != nil {
		return string(raw), false
	}

	parts := make([]string, 0, len(result.Content))
	for _, item := range result.Content {
		if text := contentItemText(item); text != "" {
			parts = append(parts, text)
		}
	}

	if len(parts) == 0 && result.StructuredContent != nil {
		if data, err := json.Marshal(result.StructuredContent); err == nil {
			parts = append(parts, string(data))
		}
	}

	if len(parts) == 0 {
		return emptyResultContent, result.IsError
	}

	return strings.Join(parts, "\n"), result.IsError
}

func contentItemText(item map[string]any) string {
	kind := stringField(item, "type")

	switch kind {
	case "text":
		return stringField(item, "text")
	case "image", "audio":
		mimeType := stringField(item, "mimeType")
		if mimeType == "" {
			mimeType = "unknown type"
		}

		return fmt.Sprintf("[%s content (%s) omitted: tool results are text-only]", kind, mimeType)
	case "resource":
		resource, ok := item["resource"].(map[string]any)
		if !ok {
			return "[embedded resource]"
		}

		if text := stringField(resource, "text"); text != "" {
			return text
		}

		return fmt.Sprintf("[embedded resource %s]", stringField(resource, "uri"))
	case "resource_link":
		uri := stringField(item, "uri")
		name := stringField(item, "name")

		if name != "" {
			return fmt.Sprintf("[resource link %s: %s]", name, uri)
		}

		return fmt.Sprintf("[resource link %s]", uri)
	default:
		data, err := json.Marshal(item)
		if err != nil {
			return ""
		}

		return string(data)
	}
}

func stringField(item map[string]any, key string) string {
	if value, ok := item[key].(string); ok {
		return value
	}

	return ""
}
