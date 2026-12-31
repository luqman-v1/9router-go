package providers

import "testing"

// Upstream decolua/9router 5c66c584: registry ids that already carry the
// provider's vendor prefix are stripped to the bare id by alias parsing;
// the wire id must be restored for nvidia, and caps lookup must find rows
// keyed by the self-prefixed id.
func TestUpstreamModelIDV0631(t *testing.T) {
	cases := []struct{ provider, model, want string }{
		{"nvidia", "nemotron-3-ultra-550b-a55b", "nvidia/nemotron-3-ultra-550b-a55b"},
		{"nvidia", "nvidia/nemotron-3-ultra-550b-a55b", "nvidia/nemotron-3-ultra-550b-a55b"},
		{"nvidia", "meta/llama-3.1-8b-instruct", "meta/llama-3.1-8b-instruct"},
		{"openai", "gpt-4o", "gpt-4o"},
		{"nvidia", "", ""},
	}
	for _, tc := range cases {
		if got := UpstreamModelID(tc.provider, tc.model); got != tc.want {
			t.Errorf("UpstreamModelID(%q,%q) = %q, want %q", tc.provider, tc.model, got, tc.want)
		}
	}
	bare := GetCapabilitiesDetailForModel("nvidia", "nemotron-3-ultra-550b-a55b")
	full := GetCapabilitiesDetailForModel("nvidia", "nvidia/nemotron-3-ultra-550b-a55b")
	if bare.ContextWindow != full.ContextWindow || bare.MaxOutput != full.MaxOutput {
		t.Errorf("nvidia caps diverge: bare=(%d,%d) full=(%d,%d)", bare.ContextWindow, bare.MaxOutput, full.ContextWindow, full.MaxOutput)
	}
	if bare.ContextWindow <= 0 {
		t.Errorf("nvidia nemotron caps unresolved: ctx=%d", bare.ContextWindow)
	}
}

func TestKimiK32FlashCapsV0631(t *testing.T) {
	d := GetCapabilitiesDetailForModel("kimi", "k3.2-flash")
	c := GetCapabilitiesForModel("kimi", "k3.2-flash")
	if !c.Vision || !c.Reasoning || c.ContextWindow != 1048576 {
		t.Errorf("k3.2-flash caps = vision %v reasoning %v ctx %d, want true/true/1048576", c.Vision, c.Reasoning, c.ContextWindow)
	}
	if d.ContextWindow != 1048576 {
		t.Errorf("k3.2-flash detail ctx = %d, want 1048576", d.ContextWindow)
	}
}

func TestQwen4ImageCapsV0631(t *testing.T) {
	for _, prov := range []string{"alitp-intl", "qwencloud", "alims-intl"} {
		c := GetCapabilitiesForModel(prov, "qwen4-35b-a3b")
		if !c.Vision || !c.VideoInput {
			t.Errorf("%s qwen4-35b-a3b vision/video = %v/%v, want true/true (image input must survive)", prov, c.Vision, c.VideoInput)
		}
		if c.ContextWindow != 1000000 || c.MaxOutput != 262144 {
			t.Errorf("%s qwen4-35b-a3b window = %d/%d, want 1000000/262144", prov, c.ContextWindow, c.MaxOutput)
		}
	}
}
