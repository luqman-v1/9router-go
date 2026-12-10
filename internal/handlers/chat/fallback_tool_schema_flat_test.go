package chat

import (
	"bytes"
	json "encoding/json/v2"
	"testing"
)

// The wire proof: a Responses-shaped outbound body (tools[].parameters, the
// Codex/Responses wire) reaches sanitizeOutboundToolSchemas on the fallback
// path, and its uniqueItems keyword is stripped before dispatch
// (upstream decolua/9router#9e44d6cc).
func TestSanitizeOutboundToolSchemasStripsUniqueItemsOnResponsesShape(t *testing.T) {
	body := []byte(`{"model":"gpt-5-codex","tools":[{"type":"function","name":"tag","parameters":{"type":"object","properties":{"tags":{"type":"array","uniqueItems":true,"items":{"type":"string"},"description":"labels"}},"required":["tags"]}}]}`)

	out := sanitizeOutboundToolSchemas(body, "codex")
	if bytes.Contains(out, []byte("uniqueItems")) {
		t.Errorf("uniqueItems reached the dispatch: %s", out)
	}
	// The neighbouring keywords must survive the strip.
	for _, keep := range []string{`"description":"labels"`, `"required":["tags"]`, `"items":{"type":"string"}`} {
		if !bytes.Contains(out, []byte(keep)) {
			t.Errorf("%s was dropped with uniqueItems: %s", keep, out)
		}
	}
	var m map[string]any
	if err := json.Unmarshal(out, &m); err != nil {
		t.Fatalf("sanitized body no longer parses: %v", err)
	}
}

// A clean Responses-shaped body must come back byte-identical: the prompt cache
// keys on body identity, so a no-op strip is not free.
func TestSanitizeOutboundToolSchemasLeavesCleanResponsesShapeAlone(t *testing.T) {
	body := []byte(`{"model":"gpt-5-codex","tools":[{"type":"function","name":"lookup","parameters":{"type":"object","properties":{"q":{"type":"string"}}}}]}`)
	if out := sanitizeOutboundToolSchemas(body, "codex"); string(out) != string(body) {
		t.Errorf("clean body rewritten:\ngot  %s\nwant %s", out, body)
	}
}

// The chat shape is not in scope for uniqueItems: only the flat Responses shape
// gained the strip, so a chat-shaped body is unchanged by it.
func TestSanitizeOutboundToolSchemasLeavesChatShapeUniqueItems(t *testing.T) {
	body := []byte(`{"model":"gpt-5-codex","tools":[{"type":"function","function":{"name":"tag","parameters":{"type":"object","properties":{"tags":{"type":"array","uniqueItems":true,"items":{"type":"string"}}}}}}]}`)
	out := sanitizeOutboundToolSchemas(body, "codex")
	if !bytes.Contains(out, []byte("uniqueItems")) {
		t.Errorf("chat-shaped uniqueItems stripped out of scope: %s", out)
	}
}
