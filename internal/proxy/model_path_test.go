package proxy

import "testing"

func TestModelURLSegment(t *testing.T) {
	for _, id := range []string{"", ".", ".."} {
		if _, err := ModelURLSegment(id); err == nil {
			t.Errorf("ModelURLSegment(%q) = nil error, want refusal", id)
		}
	}
	cases := map[string]string{
		"gpt-4o":                     "gpt-4o",
		"gemini-3-flash":             "gemini-3-flash",
		"anthropic.claude-v2:0":      "anthropic.claude-v2:0",
		"claude-3-5-sonnet@20240620": "claude-3-5-sonnet@20240620",
		"meta-llama/llama-3.1-70b":   "meta-llama%2Fllama-3.1-70b",
		"hf:openai/gpt-oss-120b":     "hf:openai%2Fgpt-oss-120b",
		"model with space":           "model%20with%20space",
		"model?alt=sse":              "model%3Falt=sse",
		"model#fragment":             "model%23fragment",
		"model/../../etc":            "model%2F..%2F..%2Fetc",
		"a:b":                        "a:b",
	}
	for in, want := range cases {
		got, err := ModelURLSegment(in)
		if err != nil {
			t.Errorf("ModelURLSegment(%q) error = %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ModelURLSegment(%q) = %q, want %q", in, got, want)
		}
	}
}
