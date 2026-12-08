package translator

import "testing"

// A schema keyword the Gemini Schema proto does not define must be dropped by the
// sanitizer, not forwarded. Before the allowlist this list was hand-maintained, so
// every new JSON-Schema dialect keyword (2020-12 minContains/maxContains, OpenAPI
// externalDocs/discriminator/xml, $id/$anchor) reached generateContent and Google
// rejected the WHOLE request with `Unknown name "X": Cannot find field`.
func TestCleanParametersSchema_DropsKeywordsTheProtoDoesNotDefine(t *testing.T) {
	unknown := []string{
		"minContains", "maxContains", // JSON Schema 2020-12
		"externalDocs", "discriminator", "xml", // OpenAPI
		"$id", "$anchor", "$dynamicRef", // core URIs
		"contentSchema", "unevaluatedItems",
	}
	for _, kw := range unknown {
		t.Run(kw, func(t *testing.T) {
			schema := map[string]any{
				"type":       "object",
				"properties": map[string]any{"a": map[string]any{"type": "string"}},
				kw:           "value",
			}
			cleanGeminiSchema(schema)
			if _, present := schema[kw]; present {
				t.Fatalf("%q survived the sanitizer; Gemini answers 400 Unknown name %q", kw, kw)
			}
			if _, ok := schema["properties"]; !ok {
				t.Fatal("the sanitizer dropped a keyword the proto DOES define: properties")
			}
		})
	}
}

// The allowlist must not be so narrow that legitimate constraints disappear.
func TestCleanParametersSchema_KeepsDefinedKeywords(t *testing.T) {
	schema := map[string]any{
		"type":        "object",
		"description": "kept",
		"properties": map[string]any{
			"n": map[string]any{"type": "integer", "minimum": 0, "maximum": 10},
			"s": map[string]any{"type": "string", "pattern": "^a", "enum": []any{"a", "b"}},
		},
		"required": []any{"n"},
	}
	cleanGeminiSchema(schema)
	for _, k := range []string{"type", "description", "properties", "required"} {
		if _, ok := schema[k]; !ok {
			t.Fatalf("defined keyword %q was stripped", k)
		}
	}
	props := schema["properties"].(map[string]any)
	n := props["n"].(map[string]any)
	if n["minimum"] == nil || n["maximum"] == nil {
		t.Fatalf("numeric bounds are valid Gemini constraints and must survive: %v", n)
	}
}
