package executor

import (
	"encoding/json"
	"testing"
)

func TestNormalizeDeepSeekThinkingToolChoice(t *testing.T) {
	base := `{"model":"deepseek-v4-flash","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"run"}}]`
	tests := []struct {
		name      string
		body      string
		wantAuto  bool
		unchanged bool
	}{
		{name: "forced required downgrades to auto", body: base + `,"tool_choice":"required"}`, wantAuto: true},
		{name: "named object downgrades to auto", body: base + `,"tool_choice":{"type":"function","function":{"name":"run"}}}`, wantAuto: true},
		{name: "auto passes through", body: base + `,"tool_choice":"auto"}`, unchanged: true},
		{name: "none passes through", body: base + `,"tool_choice":"none"}`, unchanged: true},
		{name: "no tools keeps forced choice", body: `{"model":"deepseek-v4-flash","messages":[{"role":"user","content":"hi"}],"tool_choice":"required"}`, unchanged: true},
		{name: "explicit disabled thinking keeps forced choice", body: base + `,"tool_choice":"required","thinking":{"type":"disabled"}}`, unchanged: true},
		{name: "reasoning effort none keeps forced choice", body: base + `,"tool_choice":"required","reasoning_effort":"none"}`, unchanged: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := NormalizeDeepSeekThinkingToolChoice([]byte(tt.body))
			if tt.unchanged {
				if string(out) != tt.body {
					t.Fatalf("body changed when it should not:\ngot  %s\nwant %s", out, tt.body)
				}
				return
			}
			var m map[string]any
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatalf("output is not valid JSON: %v", err)
			}
			if got, _ := m["tool_choice"].(string); got != "auto" {
				t.Errorf("tool_choice = %v, want auto", m["tool_choice"])
			}
		})
	}
}

func TestNormalizeDeepSeekThinkingToolChoice_MalformedJSON(t *testing.T) {
	in := []byte(`{not-json`)
	if out := NormalizeDeepSeekThinkingToolChoice(in); string(out) != string(in) {
		t.Error("malformed input must be returned untouched")
	}
}

func TestDowngradeForcedToolChoice(t *testing.T) {
	base := `{"model":"stealth/tinsel-alpha","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"run"}}]`
	tests := []struct {
		name      string
		body      string
		wantAuto  bool
		unchanged bool
	}{
		{name: "required passes through", body: base + `,"tool_choice":"required"}`, unchanged: true},
		{name: "named object downgrades to auto", body: base + `,"tool_choice":{"type":"function","function":{"name":"run"}}}`, wantAuto: true},
		{name: "hosted web_search pin downgrades to auto", body: base + `,"tool_choice":{"type":"web_search"}}`, wantAuto: true},
		{name: "auto passes through", body: base + `,"tool_choice":"auto"}`, unchanged: true},
		{name: "none passes through", body: base + `,"tool_choice":"none"}`, unchanged: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := DowngradeForcedToolChoice([]byte(tt.body))
			if tt.unchanged {
				if string(out) != tt.body {
					t.Fatalf("body changed when it should not:\ngot  %s\nwant %s", out, tt.body)
				}
				return
			}
			var m map[string]any
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatalf("output is not valid JSON: %v", err)
			}
			if got, _ := m["tool_choice"].(string); got != "auto" {
				t.Errorf("tool_choice = %v, want auto", m["tool_choice"])
			}
			if len(m["tools"].([]any)) != 1 {
				t.Errorf("declared tools must survive the downgrade: %s", out)
			}
		})
	}
}

func TestDowngradeForcedToolChoice_MalformedJSON(t *testing.T) {
	in := []byte(`{not-json`)
	if out := DowngradeForcedToolChoice(in); string(out) != string(in) {
		t.Error("malformed input must be returned untouched")
	}
}

func TestDowngradeRejectedToolChoice(t *testing.T) {
	named := []byte(`{"model":"temporary-model","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"run"}}],"tool_choice":{"type":"function","function":{"name":"run"}}}`)
	tests := []struct {
		name      string
		status    int
		detail    string
		body      []byte
		wantRetry bool
	}{
		{name: "structured unsupported code", status: 400, detail: `{"error":{"code":"unsupported_tool_choice"}}`, body: named, wantRetry: true},
		{name: "prose supports-only refusal", status: 400, detail: `{"error":{"message":"This model supports only tool_choice \"auto\", \"required\" or \"none\""}}`, body: named, wantRetry: true},
		{name: "422 structured refusal", status: 422, detail: `unsupported_tool_choice`, body: named, wantRetry: true},
		{name: "other 400 untouched", status: 400, detail: `{"error":{"message":"invalid schema"}}`, body: named},
		{name: "non-400 untouched", status: 429, detail: `unsupported_tool_choice`, body: named},
		{name: "accepted required untouched", status: 400, detail: `unsupported_tool_choice`, body: []byte(`{"model":"temporary-model","tool_choice":"required"}`)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, ok := DowngradeRejectedToolChoice(tt.body, tt.status, []byte(tt.detail))
			if ok != tt.wantRetry {
				t.Fatalf("retry = %v, want %v; body=%s", ok, tt.wantRetry, out)
			}
			if !ok {
				if string(out) != string(tt.body) {
					t.Fatalf("non-retry body changed:\ngot  %s\nwant %s", out, tt.body)
				}
				return
			}
			var m map[string]any
			if err := json.Unmarshal(out, &m); err != nil {
				t.Fatalf("decode rewritten body: %v", err)
			}
			if got := m["tool_choice"]; got != "auto" {
				t.Errorf("rewritten tool_choice = %#v, want auto", got)
			}
		})
	}
}
