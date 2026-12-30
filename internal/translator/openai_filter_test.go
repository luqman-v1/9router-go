package translator

import (
	"encoding/json/jsontext"
	json "encoding/json/v2"
	"testing"
)

func filterBody(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	return filterBodyWith(t, body, FilterOptions{})
}

func filterBodyWith(t *testing.T, body map[string]any, opts FilterOptions) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return FilterToOpenAIFormat(m, opts)
}

func TestFilterToOpenAIFormat(t *testing.T) {
	t.Run("messages missing returns identical", func(t *testing.T) {
		in := map[string]any{"model": "m"}
		if got := FilterToOpenAIFormat(in, FilterOptions{}); len(got) != 1 {
			t.Fatalf("changed: %+v", got)
		}
	})
	t.Run("developer becomes system", func(t *testing.T) {
		out := filterBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "developer", "content": "be nice"},
		}})
		msgs := out["messages"].([]any)
		if msgs[0].(map[string]any)["role"] != "system" {
			t.Fatalf("role = %+v", msgs[0])
		}
	})
	t.Run("thinking blocks dropped, signature stripped", func(t *testing.T) {
		out := filterBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "thinking", "thinking": "hmm"},
				map[string]any{"type": "redacted_thinking", "data": "x"},
				map[string]any{"type": "text", "text": "hi", "signature": "sig", "cache_control": map[string]any{}},
				map[string]any{"type": "tool_use", "id": "1"},
			}},
		}})
		parts := out["messages"].([]any)[0].(map[string]any)["content"].([]any)
		if len(parts) != 1 || parts[0].(map[string]any)["type"] != "text" {
			t.Fatalf("parts = %+v", parts)
		}
		if _, has := parts[0].(map[string]any)["signature"]; has {
			t.Fatalf("signature kept: %+v", parts[0])
		}
	})
	t.Run("all dropped message removed by empty filter", func(t *testing.T) {
		out := filterBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "assistant", "content": []any{
				map[string]any{"type": "thinking", "thinking": "hmm"},
			}},
			map[string]any{"role": "user", "content": "hi"},
		}})
		msgs := out["messages"].([]any)
		if len(msgs) != 1 || msgs[0].(map[string]any)["role"] != "user" {
			t.Fatalf("messages = %+v", msgs)
		}
	})
	t.Run("empty tools deleted", func(t *testing.T) {
		out := filterBody(t, map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			"tools":    []any{},
		})
		if _, has := out["tools"]; has {
			t.Fatalf("tools kept: %+v", out)
		}
	})
	t.Run("claude tools normalised", func(t *testing.T) {
		out := filterBody(t, map[string]any{
			"messages": []any{map[string]any{"role": "user", "content": "hi"}},
			"tools": []any{
				map[string]any{"name": "w", "description": "d", "input_schema": map[string]any{"type": "object"}},
				map[string]any{"functionDeclarations": []any{
					map[string]any{"name": "g", "parameters": map[string]any{"type": "object"}},
				}},
			},
		})
		tools := out["tools"].([]any)
		if len(tools) != 2 {
			t.Fatalf("tools = %+v", tools)
		}
		fn := tools[0].(map[string]any)
		if fn["type"] != "function" || fn["function"].(map[string]any)["name"] != "w" {
			t.Fatalf("tool = %+v", fn)
		}
	})
	t.Run("tool_choice normalised", func(t *testing.T) {
		out := filterBody(t, map[string]any{
			"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
			"tool_choice": map[string]any{"type": "any"},
		})
		if out["tool_choice"] != "required" {
			t.Fatalf("tool_choice = %+v", out["tool_choice"])
		}
		out = filterBody(t, map[string]any{
			"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
			"tool_choice": map[string]any{"type": "tool", "name": "w"},
		})
		tc := out["tool_choice"].(map[string]any)
		if tc["function"].(map[string]any)["name"] != "w" {
			t.Fatalf("tool_choice = %+v", tc)
		}
	})
	t.Run("tool_result kept", func(t *testing.T) {
		out := filterBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "tool_result", "tool_use_id": "1", "content": "ok"},
			}},
		}})
		parts := out["messages"].([]any)[0].(map[string]any)["content"].([]any)
		if len(parts) != 1 || parts[0].(map[string]any)["type"] != "tool_result" {
			t.Fatalf("parts = %+v", parts)
		}
	})
	// Sweep dispositions: this filter normalises messages and tools only.
	// Removing request-level dialect keys is thinking.Strip's job, so every
	// client reasoning dialect must pass through it unchanged.
	t.Run("top-level dialect keys pass through", func(t *testing.T) {
		out := filterBody(t, map[string]any{
			"model":            "m",
			"reasoning_effort": "high",
			"thinking":         map[string]any{"type": "enabled"},
			"reasoning":        map[string]any{"effort": "high"},
			"output_config":    map[string]any{"effort": "high"},
			"enable_thinking":  true,
			"params":           map[string]any{"reasoning_effort": "high"},
			"messages":         []any{map[string]any{"role": "user", "content": "hi"}},
		})
		for _, k := range []string{"reasoning_effort", "thinking", "reasoning", "output_config", "enable_thinking", "params"} {
			if _, has := out[k]; !has {
				t.Errorf("%q dropped by the OpenAI filter", k)
			}
		}
		if _, has := out["params"].(map[string]any)["reasoning_effort"]; !has {
			t.Errorf("params.reasoning_effort dropped by the OpenAI filter")
		}
	})
	t.Run("assistant tool_calls keeps the calls and drops the thinking block", func(t *testing.T) {
		// Upstream's filterToOpenAIFormat returns an assistant message with
		// tool_calls as-is (open-sse/translator/formats/openai.js:25). The
		// shortcut keeps the OpenAI contract — tool_calls plus its text — but a
		// Claude thinking block on the same turn is not a content part an
		// OpenAI-compatible upstream accepts: one that serves text parts only
		// answers 400 "only text content parts are supported" (opencode free
		// lane, litellm Custom_openaiException) and the turn dies with it.
		out := filterBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "1"}},
				"content": []any{
					map[string]any{"type": "thinking", "thinking": "hmm"},
					map[string]any{"type": "text", "text": "hi"},
				}},
		}})
		msg := out["messages"].([]any)[0].(map[string]any)
		if _, has := msg["tool_calls"]; !has {
			t.Fatalf("tool_calls dropped by the filter: %+v", msg)
		}
		parts := msg["content"].([]any)
		if len(parts) != 1 || parts[0].(map[string]any)["type"] != "text" {
			t.Fatalf("parts = %+v, want only the text block on the tool_calls turn", parts)
		}
	})
	t.Run("assistant tool_calls with only thinking gets an empty text block", func(t *testing.T) {
		// The turn must stay valid: an empty content array is not the OpenAI
		// contract, an empty text part is.
		out := filterBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": "go"},
			map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": "1"}},
				"content": []any{map[string]any{"type": "thinking", "thinking": "hmm"}}},
			map[string]any{"role": "tool", "tool_call_id": "1", "content": "ok"},
		}})
		msgs := out["messages"].([]any)
		if len(msgs) != 3 {
			t.Fatalf("messages = %d, want the tool_calls turn kept", len(msgs))
		}
		msg := msgs[1].(map[string]any)
		if _, has := msg["tool_calls"]; !has {
			t.Fatalf("tool_calls dropped by the filter: %+v", msg)
		}
		parts := msg["content"].([]any)
		if len(parts) != 1 || parts[0].(map[string]any)["type"] != "text" {
			t.Fatalf("parts = %+v, want one empty text block", parts)
		}
	})
	t.Run("cache_control is stripped unless the provider keeps it", func(t *testing.T) {
		body := map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "hi", "signature": "sig",
					"cache_control": map[string]any{"type": "ephemeral"}},
			}},
		}}
		out := filterBody(t, body)
		part := out["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
		if _, has := part["cache_control"]; has {
			t.Fatalf("cache_control must be stripped by default: %+v", part)
		}
		if _, has := part["signature"]; has {
			t.Fatalf("signature must always be stripped: %+v", part)
		}

		out = filterBodyWith(t, body, FilterOptions{PreserveCacheControl: true})
		part = out["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)
		if _, has := part["cache_control"]; !has {
			t.Fatalf("a provider that keeps cache_control must keep it: %+v", part)
		}
		if _, has := part["signature"]; has {
			t.Fatalf("signature must always be stripped: %+v", part)
		}
	})
	t.Run("user thinking-only message dropped", func(t *testing.T) {
		out := filterBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "thinking", "thinking": "hmm"},
				map[string]any{"type": "redacted_thinking", "data": "d"},
			}},
		}})
		if msgs := out["messages"].([]any); len(msgs) != 0 {
			t.Fatalf("messages = %+v, want the emptied message removed", msgs)
		}
	})
	t.Run("user with missing or null content dropped", func(t *testing.T) {
		out := filterBody(t, map[string]any{"messages": []any{
			map[string]any{"role": "user"},
			map[string]any{"role": "user", "content": nil},
			map[string]any{"role": "user", "content": "hi"},
		}})
		msgs := out["messages"].([]any)
		if len(msgs) != 1 || msgs[0].(map[string]any)["content"] != "hi" {
			t.Fatalf("messages = %+v, want only user message with content", msgs)
		}
	})
}

func TestNormalizeToolChoice(t *testing.T) {
	tests := []struct {
		name string
		in   map[string]any
		want any // expected tool_choice value after filtering
	}{
		{
			name: "flat function tool_choice normalized to nested",
			in: map[string]any{
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
				"tool_choice": map[string]any{"type": "function", "name": "search"},
			},
			want: map[string]any{
				"type":     "function",
				"function": map[string]any{"name": "search"},
			},
		},
		{
			name: "flat tool (Claude-shaped) tool_choice normalized to nested",
			in: map[string]any{
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
				"tool_choice": map[string]any{"type": "tool", "name": "search"},
			},
			want: map[string]any{
				"type":     "function",
				"function": map[string]any{"name": "search"},
			},
		},
		{
			name: "nested function tool_choice preserved",
			in: map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
				"tool_choice": map[string]any{
					"type":     "function",
					"function": map[string]any{"name": "search"},
				},
			},
			want: map[string]any{
				"type":     "function",
				"function": map[string]any{"name": "search"},
			},
		},
		{
			name: "flat function with missing name left unchanged",
			in: map[string]any{
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
				"tool_choice": map[string]any{"type": "function"},
			},
			want: map[string]any{"type": "function"},
		},
		{
			name: "flat function with empty name left unchanged",
			in: map[string]any{
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
				"tool_choice": map[string]any{"type": "function", "name": ""},
			},
			want: map[string]any{"type": "function", "name": ""},
		},
		{
			name: "none choice maps to none string",
			in: map[string]any{
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
				"tool_choice": map[string]any{"type": "none"},
			},
			want: "none",
		},
		{
			name: "any choice maps to required",
			in: map[string]any{
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
				"tool_choice": map[string]any{"type": "any"},
			},
			want: "required",
		},
		{
			name: "string choice passes through untouched",
			in: map[string]any{
				"messages":    []any{map[string]any{"role": "user", "content": "hi"}},
				"tool_choice": "required",
			},
			want: "required",
		},
	}

	enc := json.Deterministic(true)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := filterBody(t, tt.in)
			gotJSON, err := json.Marshal(out["tool_choice"], enc)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			wantJSON, err := json.Marshal(tt.want, enc)
			if err != nil {
				t.Fatalf("marshal want: %v", err)
			}
			if string(gotJSON) != string(wantJSON) {
				t.Errorf("tool_choice = %s, want %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestStripContentTypes(t *testing.T) {
	body := func() map[string]any {
		return map[string]any{"messages": []any{
			map[string]any{"role": "user", "content": []any{
				map[string]any{"type": "text", "text": "hi"},
				map[string]any{"type": "image_url", "image_url": map[string]any{}},
				map[string]any{"type": "input_audio", "input_audio": map[string]any{}},
			}},
			map[string]any{"role": "user", "content": "plain"},
		}}
	}
	b := body()
	StripContentTypes(b, []string{"image", "audio"})
	parts := b["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(parts) != 1 || parts[0].(map[string]any)["type"] != "text" {
		t.Fatalf("parts = %+v", parts)
	}
	if c := b["messages"].([]any)[1].(map[string]any)["content"]; c != "plain" {
		t.Fatalf("string content touched: %v", c)
	}
	b = body()
	StripContentTypes(b, []string{"image"})
	parts = b["messages"].([]any)[0].(map[string]any)["content"].([]any)
	if len(parts) != 2 {
		t.Fatalf("partial strip = %+v", parts)
	}
	b = body()
	StripContentTypes(b, nil)
	if len(b["messages"].([]any)[0].(map[string]any)["content"].([]any)) != 3 {
		t.Fatal("empty list stripped")
	}
	// emptied array becomes "".
	b = map[string]any{"messages": []any{
		map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "image_url"},
		}},
	}}
	StripContentTypes(b, []string{"image"})
	if b["messages"].([]any)[0].(map[string]any)["content"] != "" {
		t.Fatalf("emptied = %+v", b["messages"])
	}
}

// A tool declaration with no description, or with "", must not carry
// "description": "" to the wire: Bedrock Converse rejects that with HTTP 400
// (Bifrost prior art 8b159112ed (#10464) — not decolua parity).
func TestNormalizeToolsOmitsEmptyDescription(t *testing.T) {
	const emptySchema = `{"properties":{},"type":"object"}`
	tests := []struct {
		name        string
		tool        map[string]any
		wantDesc    string
		wantNoDesc  bool
		wantParams  string
		cacheMarked bool
	}{
		{
			name: "input_schema without description",
			tool: map[string]any{
				"name":         "read",
				"input_schema": jsontext.Value(emptySchema),
			},
			wantNoDesc: true,
			wantParams: emptySchema,
		},
		{
			name: "input_schema with empty description",
			tool: map[string]any{
				"name":         "read",
				"description":  "",
				"input_schema": jsontext.Value(emptySchema),
			},
			wantNoDesc: true,
			wantParams: emptySchema,
		},
		{
			name: "input_schema with description",
			tool: map[string]any{
				"name":         "read",
				"description":  "read a file",
				"input_schema": jsontext.Value(emptySchema),
			},
			wantDesc:   "read a file",
			wantParams: emptySchema,
		},
		{
			name: "input_schema without description keeps cache_control",
			tool: map[string]any{
				"name":          "read",
				"input_schema":  jsontext.Value(emptySchema),
				"cache_control": map[string]any{"type": "ephemeral"},
			},
			wantNoDesc:  true,
			wantParams:  emptySchema,
			cacheMarked: true,
		},
		{
			name:        "description only with empty description",
			tool:        map[string]any{"name": "noop", "description": ""},
			wantNoDesc:  true,
			wantParams:  `{"properties":{},"type":"object"}`,
			cacheMarked: false,
		},
		{
			name:        "description only with description",
			tool:        map[string]any{"name": "noop", "description": "does nothing"},
			wantDesc:    "does nothing",
			wantParams:  `{"properties":{},"type":"object"}`,
			cacheMarked: false,
		},
	}

	enc := json.Deterministic(true)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := filterBodyWith(t, map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
				"tools":    []any{tt.tool},
			}, FilterOptions{PreserveCacheControl: true})
			tools, ok := out["tools"].([]any)
			if !ok || len(tools) != 1 {
				t.Fatalf("tools = %+v", out["tools"])
			}
			fnWrap := tools[0].(map[string]any)
			if fnWrap["type"] != "function" {
				t.Fatalf("type = %v", fnWrap["type"])
			}
			if _, marked := fnWrap["cache_control"]; marked != tt.cacheMarked {
				t.Fatalf("cache_control present = %v, want %v", marked, tt.cacheMarked)
			}
			fn := fnWrap["function"].(map[string]any)
			if fn["name"] != tt.tool["name"] {
				t.Errorf("name = %v, want %v", fn["name"], tt.tool["name"])
			}
			desc, has := fn["description"]
			switch {
			case tt.wantNoDesc && has:
				t.Errorf("description = %q, want the key omitted", desc)
			case !tt.wantNoDesc && !has:
				t.Errorf("description omitted, want %q", tt.wantDesc)
			case !tt.wantNoDesc && desc != tt.wantDesc:
				t.Errorf("description = %q, want %q", desc, tt.wantDesc)
			}
			gotParams, err := json.Marshal(fn["parameters"], enc)
			if err != nil {
				t.Fatalf("marshal parameters: %v", err)
			}
			if string(gotParams) != tt.wantParams {
				t.Errorf("parameters = %s, want %s", gotParams, tt.wantParams)
			}
		})
	}
}

func TestNormalizeToolsFunctionDeclarationsOmitsEmptyDescription(t *testing.T) {
	decl := func(extra map[string]any) map[string]any {
		d := map[string]any{"name": "read_file"}
		for k, v := range extra {
			d[k] = v
		}
		return map[string]any{"functionDeclarations": []any{d}}
	}
	params := `{"properties":{},"type":"object"}`
	tests := []struct {
		name       string
		decl       map[string]any
		wantDesc   string
		wantNoDesc bool
	}{
		{name: "declaration without description", decl: decl(nil), wantNoDesc: true},
		{name: "declaration with empty description", decl: decl(map[string]any{"description": ""}), wantNoDesc: true},
		{name: "declaration with description", decl: decl(map[string]any{"description": "read a file"}), wantDesc: "read a file"},
	}

	enc := json.Deterministic(true)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := filterBody(t, map[string]any{
				"messages": []any{map[string]any{"role": "user", "content": "hi"}},
				"tools":    []any{tt.decl},
			})
			tools := out["tools"].([]any)
			if len(tools) != 1 {
				t.Fatalf("tools = %+v", tools)
			}
			fn := tools[0].(map[string]any)["function"].(map[string]any)
			desc, has := fn["description"]
			switch {
			case tt.wantNoDesc && has:
				t.Errorf("description = %q, want the key omitted", desc)
			case !tt.wantNoDesc && !has:
				t.Errorf("description omitted, want %q", tt.wantDesc)
			case !tt.wantNoDesc && desc != tt.wantDesc:
				t.Errorf("description = %q, want %q", desc, tt.wantDesc)
			}
			gotParams, err := json.Marshal(fn["parameters"], enc)
			if err != nil {
				t.Fatalf("marshal parameters: %v", err)
			}
			if string(gotParams) != params {
				t.Errorf("parameters = %s, want %s", gotParams, params)
			}
		})
	}
}
