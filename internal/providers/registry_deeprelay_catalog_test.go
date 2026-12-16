package providers

import "testing"

// DeepRelay's live catalogue mixes chat, embedding, image and video ids; only
// the chat-capable subset is seeded (upstream decolua/9router@db83e88b). The
// gateway serves the provider-prefixed spelling (deeprelay/<id>), so that is the
// shape asserted here; the three non-chat rows are filtered out of the LLM list
// by ProviderModelKinds and asserted in TestKnownProviders_DeepRelay.
func TestDeeprelayChatCatalogUpstreamParity(t *testing.T) {
	published := map[string]bool{}
	for _, m := range GetProviderModels("deeprelay") {
		published[m] = true
	}

	// The 12 chat ids upstream seeds that this catalog carried none of on
	// 2026-12-16 (the other five — deepseek-v4.1-flash, deepseek-v4-pro,
	// glm-5.3, kimi-k3, qwen3.6-plus — were already present).
	for _, id := range []string{
		"kimi-k3.1-pro", "glm-5.3-flash", "glm-5.2", "qwen3.8-max",
		"qwen3.8-flash", "qwen3.7-max", "qwen3.7-plus", "qwen3.5-9b",
		"minimax-m3.1-flash", "muse-spark-open-816b-a42b", "muse-glimmer-30b",
		"gpt-oss-120b",
	} {
		full := "deeprelay/" + id
		if !published[full] {
			t.Errorf("deeprelay catalog is missing %q (upstream decolua/9router@db83e88b seeds it); catalog: %v", full, GetProviderModels("deeprelay"))
		}
	}
}

// Every seeded id must resolve a window: the family patterns and per-provider
// rows are the source, and the 128000/4096 floor is what an id with no row at
// all falls to. muse-glimmer-30b has no row anywhere (upstream publishes no
// window for it either), so it is the one id namespaced to the floor; the rest
// assert the figures the repo actually resolves, none of them invented here.
func TestDeeprelayChatCatalogWindows(t *testing.T) {
	for _, tt := range []struct {
		model           string
		wantCW, wantMax int
	}{
		{"deeprelay/kimi-k3.1-pro", 1048576, 131072},
		{"deeprelay/glm-5.3-flash", 1000000, 131072},
		{"deeprelay/glm-5.2", 1000000, 131072},
		{"deeprelay/qwen3.8-max", 1000000, 65536},
		{"deeprelay/qwen3.8-flash", 1000000, 65536},
		{"deeprelay/qwen3.7-max", 1000000, 65536},
		{"deeprelay/qwen3.7-plus", 1000000, 65536},
		{"deeprelay/qwen3.5-9b", 1000000, 65536},
		{"deeprelay/minimax-m3.1-flash", 1000000, 131072},
		{"deeprelay/muse-spark-open-816b-a42b", 1048576, 131072},
		{"deeprelay/gpt-oss-120b", 131072, 4096},
		// No Go row and no upstream window: the 128000/4096 floor.
		{"deeprelay/muse-glimmer-30b", 128000, 4096},
	} {
		d := GetCapabilitiesDetailForModel("deeprelay", tt.model)
		if d.ContextWindow != tt.wantCW || d.MaxOutput != tt.wantMax {
			t.Errorf("%s limits = (%d, %d), want (%d, %d)", tt.model, d.ContextWindow, d.MaxOutput, tt.wantCW, tt.wantMax)
		}
	}
}
