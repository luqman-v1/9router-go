package tokensaver

import (
	"strings"
	"testing"
)

// TestApplyReaAllowNoopReportsNoChange pins the second pass contract: a body
// that already carries REAAllowText is the body ApplyReaAllow is supposed to
// return unchanged, with did=false, so the caller does not rewrite or reorder
// a request for no reason. The old implementation always marshalled and
// returned did=true even when no strip and no injection happened.
func TestApplyReaAllowNoopReportsNoChange(t *testing.T) {
	withREA := paraIdentity + reaSep + REAAllowText
	cases := []struct {
		name   string
		format string
		body   string
	}{
		{
			name:   "claude top-level system",
			format: "claude",
			body:   `{"system":` + jstr(withREA) + `}`,
		},
		{
			name:   "openai chat system message",
			format: "openai",
			body:   `{"messages":[{"role":"system","content":` + jstr(withREA) + `},{"role":"user","content":"hi"}]}`,
		},
		{
			name:   "openai responses instructions",
			format: "openai-responses",
			body:   `{"instructions":` + jstr(withREA) + `,"input":[]}`,
		},
		{
			name:   "gemini system instruction part",
			format: "gemini",
			body:   `{"systemInstruction":{"parts":[{"text":` + jstr(withREA) + `}]},"contents":[]}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, did := ApplyReaAllow([]byte(tc.body), tc.format)
			if did {
				t.Fatalf("ApplyReaAllow reported did=true for a body already carrying the prompt")
			}
			if string(out) != tc.body {
				t.Fatalf("body was rewritten for a no-op pass:\n got %s\nwant %s", out, tc.body)
			}

			second, secondDid := ApplyReaAllow(out, tc.format)
			if secondDid {
				t.Fatalf("second ApplyReaAllow pass reported did=true: %s", second)
			}
			if string(second) != tc.body {
				t.Fatalf("second pass changed the body:\n got %s\nwant %s", second, tc.body)
			}
			if strings.Count(string(second), REAAllowText) != 1 {
				t.Fatalf("REA count = %d, want exactly 1", strings.Count(string(second), REAAllowText))
			}
		})
	}
}
