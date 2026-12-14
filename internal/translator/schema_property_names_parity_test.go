package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"testing"
)

// #2327 (upstream decolua/9router befb210b): the cleaner walks a schema node's
// keywords. A `properties` value is a dictionary keyed by **parameter name**, so
// a parameter literally called `required`, `type` or `x-option` is a name, not a
// keyword — it must survive byte-identical whatever its schema value is. JSON
// Schema allows boolean schemas and generators emit null/string placeholders, so
// every shape is covered.
func TestCleanGeminiSchemaPropertyNamesSurviveNonSchemaValues(t *testing.T) {
	names := []string{"type", "required", "items", "properties", "x-option"}
	for _, shape := range []string{`{"type":"string"}`, `true`, `null`, `"s"`} {
		for _, name := range names {
			t.Run(shape+"/"+name, func(t *testing.T) {
				raw := jsontext.Value(`{"type":"object","properties":{"` + name + `":` + shape +
					`},"required":["` + name + `"]}`)
				out := CleanParametersSchema(raw)

				var parsed struct {
					Properties map[string]any `json:"properties"`
					Required   []string       `json:"required"`
				}
				if err := json.Unmarshal(out, &parsed); err != nil {
					t.Fatalf("decode cleaned schema: %v (%s)", err, out)
				}
				if _, ok := parsed.Properties[name]; !ok {
					t.Fatalf("parameter %q was deleted (value %s by construction):\n%s", name, shape, out)
				}
				if len(parsed.Required) != 1 || parsed.Required[0] != name {
					t.Fatalf("required no longer names %q: %v (%s)", name, parsed.Required, out)
				}
			})
		}
	}
}

// The upstream patch's own case: keyword-shaped parameter names survive, and
// `required` is filtered to names that exist and deduplicated.
func TestCleanGeminiSchemaPropertyNamesInRequiredList(t *testing.T) {
	raw := jsontext.Value(`{"type":"object","unknownKeyword":true,"properties":{` +
		`"type":{"type":"string"},` +
		`"required":{"type":"string"},` +
		`"items":{"type":"integer"},` +
		`"properties":{"type":"boolean"},` +
		`"x-option":{"type":"string"}},` +
		`"required":["type","required","items","properties","x-option","missing","items"]}`)
	out := CleanParametersSchema(raw)

	var parsed struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("decode cleaned schema: %v (%s)", err, out)
	}
	for _, name := range []string{"type", "required", "items", "properties", "x-option"} {
		if _, ok := parsed.Properties[name]; !ok {
			t.Errorf("parameter %q was deleted:\n%s", name, out)
		}
	}
	want := []string{"type", "required", "items", "properties", "x-option"}
	if len(parsed.Required) != len(want) {
		t.Fatalf("required = %v, want %v (deduped, missing dropped):\n%s", parsed.Required, want, out)
	}
	for i, name := range want {
		if parsed.Required[i] != name {
			t.Fatalf("required = %v, want %v:\n%s", parsed.Required, want, out)
		}
	}
}

// Nested MCP-tool shape: an inner parameter named `required` is an array schema,
// not the enclosing object's required list.
func TestCleanGeminiSchemaPropertyNamesNestedMCP(t *testing.T) {
	raw := jsontext.Value(`{"type":"object","properties":{"requestedSchema":{"type":"object","properties":{` +
		`"required":{"type":"array","items":{"type":"string","unknownKeyword":true}}},` +
		`"required":["required","missing"]}}}`)
	out := CleanParametersSchema(raw)

	var parsed struct {
		Properties map[string]struct {
			Properties map[string]struct {
				Type  string         `json:"type"`
				Items map[string]any `json:"items"`
			} `json:"properties"`
			Required []string `json:"required"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		t.Fatalf("decode cleaned schema: %v (%s)", err, out)
	}
	inner, ok := parsed.Properties["requestedSchema"].Properties["required"]
	if !ok {
		t.Fatalf("nested parameter \"required\" was deleted:\n%s", out)
	}
	if inner.Type != "array" {
		t.Fatalf("nested parameter \"required\" type = %q, want array:\n%s", inner.Type, out)
	}
	if _, ok := inner.Items["unknownKeyword"]; ok {
		t.Fatalf("unknownKeyword leaked through cleaning:\n%s", out)
	}
	if req := parsed.Properties["requestedSchema"].Required; len(req) != 1 || req[0] != "required" {
		t.Fatalf("nested required = %v, want [required]:\n%s", req, out)
	}
}
