package executor

import (
	"testing"
)

func TestSanitizeUnsatisfiableMinProperties(t *testing.T) {
	t.Run("strips minProperties 1 with empty properties and additionalProperties false", func(t *testing.T) {
		req := map[string]any{
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name": "empty_obj_tool",
						"parameters": map[string]any{
							"type":                 "object",
							"properties":           map[string]any{},
							"minProperties":        float64(1),
							"additionalProperties": false,
						},
					},
				},
			},
		}
		if !sanitizeOpencodeGoSchemas(req) {
			t.Fatal("expected schema to be modified")
		}
		params := req["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)
		if _, exists := params["minProperties"]; exists {
			t.Fatalf("expected minProperties to be stripped, got %v", params["minProperties"])
		}
		if params["additionalProperties"] != false {
			t.Fatalf("expected additionalProperties to remain false, got %v", params["additionalProperties"])
		}
	})

	t.Run("strips nested unsatisfiable minProperties in properties items and anyOf", func(t *testing.T) {
		req := map[string]any{
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name": "nested_tool",
						"parameters": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"bad": map[string]any{
									"type":                 "object",
									"minProperties":        1,
									"additionalProperties": false,
								},
								"list": map[string]any{
									"type": "array",
									"items": map[string]any{
										"type":                 "object",
										"properties":           map[string]any{"a": map[string]any{"type": "string"}},
										"minProperties":        int64(2),
										"additionalProperties": false,
									},
								},
								"choice": map[string]any{
									"anyOf": []any{
										map[string]any{
											"type":                 "object",
											"properties":           map[string]any{},
											"minProperties":        float64(1),
											"additionalProperties": false,
										},
									},
								},
							},
						},
					},
				},
			},
		}
		if !sanitizeOpencodeGoSchemas(req) {
			t.Fatal("expected nested schemas to be modified")
		}
		props := req["tools"].([]any)[0].(map[string]any)["function"].(map[string]any)["parameters"].(map[string]any)["properties"].(map[string]any)
		if _, exists := props["bad"].(map[string]any)["minProperties"]; exists {
			t.Error("expected nested bad.minProperties to be stripped")
		}
		items := props["list"].(map[string]any)["items"].(map[string]any)
		if _, exists := items["minProperties"]; exists {
			t.Error("expected nested items.minProperties to be stripped")
		}
		branch := props["choice"].(map[string]any)["anyOf"].([]any)[0].(map[string]any)
		if _, exists := branch["minProperties"]; exists {
			t.Error("expected nested anyOf[0].minProperties to be stripped")
		}
	})

	t.Run("preserves valid minProperties schemas", func(t *testing.T) {
		req := map[string]any{
			"tools": []any{
				map[string]any{
					"type": "function",
					"function": map[string]any{
						"name": "valid_tool",
						"parameters": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"has_prop": map[string]any{
									"type":                 "object",
									"properties":           map[string]any{"k": map[string]any{"type": "string"}},
									"minProperties":        float64(1),
									"additionalProperties": false,
								},
								"open_additional": map[string]any{
									"type":                 "object",
									"properties":           map[string]any{},
									"minProperties":        float64(1),
									"additionalProperties": true,
								},
								"omitted_additional": map[string]any{
									"type":          "object",
									"properties":    map[string]any{},
									"minProperties": float64(1),
								},
								"with_pattern": map[string]any{
									"type":                 "object",
									"properties":           map[string]any{},
									"patternProperties":    map[string]any{"^x-": map[string]any{"type": "string"}},
									"minProperties":        float64(1),
									"additionalProperties": false,
								},
							},
						},
					},
				},
			},
		}
		if sanitizeOpencodeGoSchemas(req) {
			t.Fatal("expected valid schemas to remain unchanged")
		}
	})

	t.Run("sanitizes response_format json_schema schema", func(t *testing.T) {
		req := map[string]any{
			"response_format": map[string]any{
				"type": "json_schema",
				"json_schema": map[string]any{
					"name": "out",
					"schema": map[string]any{
						"type":                 "object",
						"properties":           map[string]any{},
						"minProperties":        float64(1),
						"additionalProperties": false,
					},
				},
			},
		}
		if !sanitizeOpencodeGoSchemas(req) {
			t.Fatal("expected response_format schema to be modified")
		}
		schema := req["response_format"].(map[string]any)["json_schema"].(map[string]any)["schema"].(map[string]any)
		if _, exists := schema["minProperties"]; exists {
			t.Fatalf("expected response_format minProperties to be stripped, got %v", schema["minProperties"])
		}
	})
}
