package translator

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestTranslateOpenAIToGeminiPreservesToolArgumentNumbers(t *testing.T) {
	tests := []struct {
		name string
		args string
		want string
	}{
		{"large integers and decimals", `{"id":9007199254740993,"nested":[-9223372036854775807,1.234567890123456789]}`, `{"id":9007199254740993,"nested":[-9223372036854775807,1.234567890123456789]}`},
		{"ordinary values", `{"count":2,"name":"lookup","ok":true}`, `{"count":2,"name":"lookup","ok":true}`},
		{"empty", "", `{}`},
		{"malformed", `{"id":`, `{}`},
		{"trailing data", `{"id":1} {}`, `{}`},
		{"array", `[1,2]`, `{}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input, err := json.Marshal(map[string]any{
				"model": "gemini-3.8-flash",
				"messages": []any{
					map[string]any{"role": "user", "content": "look up a record"},
					map[string]any{"role": "assistant", "tool_calls": []any{
						map[string]any{"id": "call_1", "type": "function", "function": map[string]any{
							"name": "lookup", "arguments": tt.args,
						}},
					}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			out, err := TranslateOpenAIToGemini(input)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				Contents []struct {
					Parts []struct {
						FunctionCall *struct {
							Args json.RawMessage `json:"args"`
						} `json:"functionCall"`
					} `json:"parts"`
				} `json:"contents"`
			}
			if err := json.Unmarshal(out, &got); err != nil {
				t.Fatal(err)
			}
			for _, c := range got.Contents {
				for _, p := range c.Parts {
					if p.FunctionCall != nil {
						var compact bytes.Buffer
						if err := json.Compact(&compact, p.FunctionCall.Args); err != nil {
							t.Fatal(err)
						}
						if compact.String() != tt.want {
							t.Errorf("functionCall.args = %s, want %s", compact.String(), tt.want)
						}
						return
					}
				}
			}
			t.Fatalf("no functionCall in translated request: %s", out)
		})
	}
}
