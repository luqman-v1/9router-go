package translator

import (
	"bytes"
	json "encoding/json/v2"
	"reflect"
	"testing"
)

// Codex dispatch is Responses-shaped (tools[].parameters), and that shape never
// passed through the chat-shaped normalizers: `uniqueItems` reached the upstream
// and 400'd the request (upstream decolua/9router#9e44d6cc).
func TestNormalizeToolSchemasStripsUniqueItemsOnResponsesShape(t *testing.T) {
	tools := []any{
		map[string]any{
			"type": "function",
			"name": "tag",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"tags": map[string]any{
						"type":        "array",
						"uniqueItems": true,
						"items":       map[string]any{"type": "string"},
					},
					"matrix": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":        "array",
							"uniqueItems": true,
							"items":       map[string]any{"type": "number"},
						},
					},
					"mode": map[string]any{
						"type":    "string",
						"default": "fast",
						"enum":    []any{"fast", "slow"},
					},
				},
				"required": []any{"tags"},
			},
		},
	}

	normalized, removed := NormalizeToolSchemasForProvider("codex", tools)
	if removed != 2 {
		t.Fatalf("removed = %d, want 2 (top-level + nested uniqueItems)", removed)
	}
	raw, err := json.Marshal(normalized)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if bytes.Contains(raw, []byte("uniqueItems")) {
		t.Errorf("uniqueItems survived: %s", raw)
	}
	// Guardrails: the neighboring keywords that Codex accepts must survive.
	for _, keep := range []string{`"default":"fast"`, `"enum"`, `"required"`, `"items"`} {
		if !bytes.Contains(raw, []byte(keep)) {
			t.Errorf("%s was dropped with uniqueItems: %s", keep, raw)
		}
	}
}

// A Responses-shaped schema without the keyword must come back untouched: the
// caller only re-marshals when the strip removed something, so body identity
// holds by construction. Compared with DeepEqual, not marshaled bytes — this
// harness's json does not sort map keys, so a byte compare would be a flake.
func TestNormalizeToolSchemasLeavesCleanResponsesShapeAlone(t *testing.T) {
	tools := []any{
		map[string]any{
			"type": "function",
			"name": "lookup",
			"parameters": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"q": map[string]any{"type": "string"},
				},
			},
		},
	}
	normalized, removed := NormalizeToolSchemasForProvider("codex", tools)
	if removed != 0 {
		t.Fatalf("removed = %d, want 0", removed)
	}
	if !reflect.DeepEqual(normalized, tools) {
		t.Errorf("clean schema rewritten:\nbefore %#v\nafter  %#v", tools, normalized)
	}
}

// The chat shape keeps its pattern behaviour and gains nothing else: a tool
// with no patterns and no uniqueItems is unchanged on that shape too.
func TestNormalizeToolSchemasChatShapeUnchangedByUniqueItemsStrip(t *testing.T) {
	tools := []any{
		map[string]any{
			"type": "function",
			"function": map[string]any{
				"name": "lookup",
				"parameters": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"tags": map[string]any{"type": "array", "uniqueItems": true, "items": map[string]any{"type": "string"}},
					},
				},
			},
		},
	}
	normalized, removed := NormalizeToolSchemasForProvider("codex", tools)
	raw, _ := json.Marshal(normalized)
	if !bytes.Contains(raw, []byte("uniqueItems")) {
		t.Errorf("chat-shaped uniqueItems was stripped out of scope: %s", raw)
	}
	if removed != 0 {
		t.Errorf("removed = %d, want 0 (chat shape untouched)", removed)
	}
}
