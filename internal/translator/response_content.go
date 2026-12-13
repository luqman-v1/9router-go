package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"strings"
)

// UnwrapClineEnvelope unwraps {"success":true,"data":{...}} envelope from Cline/Clinepass
// non-streaming responses (parity with open-sse/shared/clineEnvelope.js #122f23ee).
func UnwrapClineEnvelope(body []byte) []byte {
	var env struct {
		Success bool           `json:"success"`
		Data    jsontext.Value `json:"data"`
	}
	if err := json.Unmarshal(body, &env); err == nil && env.Success && len(env.Data) > 0 && env.Data[0] == '{' {
		return []byte(env.Data)
	}
	return body
}

// extractContentParts splits a content value (string or array of parts) into
// visible text and reasoning/thinking text. Mistral streams delta.content as an
// array mixing thinking and text parts.
func extractContentParts(content any) (string, string) {
	var textParts, thinkParts []string
	switch v := content.(type) {
	case nil:
		return "", ""
	case string:
		return v, ""
	case []any:
		for _, item := range v {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := m["type"].(string)
			switch typ {
			case "thinking":
				thinkParts = append(thinkParts, extractThinkingText(m))
			case "text":
				if t, ok := m["text"].(string); ok {
					textParts = append(textParts, t)
				}
			}
		}
	}
	return strings.Join(textParts, ""), strings.Join(thinkParts, "")
}

func extractThinkingText(part map[string]any) string {
	if s, ok := part["thinking"].(string); ok {
		return s
	}
	if arr, ok := part["thinking"].([]any); ok {
		var b strings.Builder
		for _, it := range arr {
			switch v := it.(type) {
			case string:
				b.WriteString(v)
			case map[string]any:
				if t, ok := v["text"].(string); ok {
					b.WriteString(t)
				}
			}
		}
		return b.String()
	}
	if t, ok := part["text"].(string); ok {
		return t
	}
	return ""
}

// deltaContentString returns the visible text of a delta content value, which may
// be a string or an array of content parts (Mistral).
func deltaContentString(content any) string {
	text, _ := extractContentParts(content)
	return text
}
