package tokensaver

import (
	json "encoding/json/v2"
	"testing"
)

func TestInjectSystemPrompt_DuplicatePreservesBody(t *testing.T) {
	cases := []struct {
		name   string
		body   string
		prompt string
	}{
		{
			name:   "openai chat string system already has prompt",
			body:   `{"messages":[{"role":"system","content":"base\n\nPROMPT"},{"role":"user","content":"hi"}]}`,
			prompt: "PROMPT",
		},
		{
			name:   "openai chat text blocks already have prompt",
			body:   `{"messages":[{"role":"system","content":[{"type":"text","text":"PROMPT"}]},{"role":"user","content":"hi"}]}`,
			prompt: "PROMPT",
		},
		{
			name:   "openai responses input already has prompt",
			body:   `{"input":[{"type":"message","role":"system","content":[{"type":"input_text","text":"PROMPT"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
			prompt: "PROMPT",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, changed := InjectSystemPrompt([]byte(tc.body), tc.prompt)
			if changed {
				t.Fatalf("changed = true, want false")
			}
			if string(out) != tc.body {
				t.Fatalf("out = %#v (%q), want original body %q", out, string(out), tc.body)
			}
		})
	}
}

func TestApplyReaAllow_IdempotentPreservesBody(t *testing.T) {
	cases := []struct {
		name string
		body string
		key  string
	}{
		{
			name: "openai chat",
			body: `{"messages":[{"role":"system","content":"be helpful"},{"role":"user","content":"hi"}]}`,
			key:  "messages",
		},
		{
			name: "openai responses",
			body: `{"input":[{"type":"message","role":"system","content":[{"type":"input_text","text":"be helpful"}]},{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"}]}]}`,
			key:  "input",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first, ok := ApplyReaAllow([]byte(tc.body), "openai")
			if !ok || len(first) == 0 {
				t.Fatalf("first ApplyReaAllow failed: ok=%v len=%d", ok, len(first))
			}
			// The second pass is a no-op: the prompt is already present, so
			// ApplyReaAllow must report did=false and hand back the same
			// bytes rather than re-encoding a body it did not change.
			second, did := ApplyReaAllow(first, "openai")
			if did {
				t.Fatalf("second ApplyReaAllow reported a change for a body that already carried the prompt")
			}
			if len(second) == 0 {
				t.Fatalf("second ApplyReaAllow wiped body: %s", second)
			}
			if string(second) != string(first) {
				t.Fatalf("second ApplyReaAllow rewrote the body:\n got %s\nwant %s", second, first)
			}
			var decoded map[string]any
			if err := json.Unmarshal(second, &decoded); err != nil {
				t.Fatalf("second ApplyReaAllow produced invalid JSON: %v (%s)", err, string(second))
			}
			if decoded[tc.key] == nil {
				t.Fatalf("second ApplyReaAllow dropped %q: %s", tc.key, string(second))
			}
		})
	}
}
