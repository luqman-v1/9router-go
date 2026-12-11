package providers

import "testing"

// Ports of upstream decolua/9router 25ec5b68 (GLM-5.4 caps, glm/glm-cn and the
// commandcode seed), 5cfa866f (commandcode zai-org/GLM-5.4 reaches /api/models
// and the Combo selector) and a7cbf256 (nvidia minimax-m3.1-flash with an
// openai thinkingFormat). Each of these models was missing from the Go catalog,
// so it never reached /api/models; adding the id without the capabilities left
// the window on the `*glm-5*` (200k) or `*minimax-m3*` fallbacks.
func TestCatalog_GLM54AndNvidiaMinimaxM31Flash(t *testing.T) {
	modelInCatalog := func(provider, model string) bool {
		for _, id := range ProviderModels[provider] {
			if id == model {
				return true
			}
		}
		return false
	}

	t.Run("registry lists the new ids", func(t *testing.T) {
		for _, tc := range []struct{ provider, model string }{
			{"glm", "glm-5.4"},
			{"glm-cn", "glm-5.4"},
			{"nvidia", "minimaxai/minimax-m3.1-flash"},
			// cmc is commandcode's uiAlias; both lists mirror upstream's one
			// registry, and the alias resolver falls back to the canonical id.
			{"commandcode", "zai-org/GLM-5.4"},
		} {
			if !modelInCatalog(tc.provider, tc.model) {
				t.Errorf("%s/%s missing from ProviderModels", tc.provider, tc.model)
			}
		}
	})

	t.Run("glm-5.4 resolves 1M/131072 with forced thinking and multimodal input", func(t *testing.T) {
		for _, provider := range []string{"glm", "glm-cn"} {
			InvalidateCapabilitiesCache()
			got := GetCapabilitiesDetailForModel(provider, "glm-5.4")
			if got.ContextWindow != 1000000 || got.MaxOutput != 131072 {
				t.Errorf("%s/glm-5.4 limits = %d/%d, want 1000000/131072",
					provider, got.ContextWindow, got.MaxOutput)
			}
			if !got.Vision || !got.VideoInput || !got.PDF {
				t.Errorf("%s/glm-5.4 vision/video/PDF = %v/%v/%v, want true/true/true",
					provider, got.Vision, got.VideoInput, got.PDF)
			}
			if got.ThinkingFormat == nil || *got.ThinkingFormat != "zai" {
				t.Errorf("%s/glm-5.4 ThinkingFormat = %v, want zai", provider, got.ThinkingFormat)
			}
			if got.ThinkingCanDisable {
				t.Errorf("%s/glm-5.4 ThinkingCanDisable = true, want false", provider)
			}
		}
	})

	t.Run("glm-5 keeps the 200k catch-all", func(t *testing.T) {
		InvalidateCapabilitiesCache()
		got := GetCapabilitiesDetailForModel("glm", "glm-5")
		if got.ContextWindow != 200000 {
			t.Errorf("glm/glm-5 ContextWindow = %d, want 200000", got.ContextWindow)
		}
		if !got.ThinkingCanDisable {
			t.Errorf("glm/glm-5 ThinkingCanDisable = false, want true")
		}
	})

	t.Run("nvidia minimax-m3.1-flash uses openai reasoning_effort", func(t *testing.T) {
		InvalidateCapabilitiesCache()
		got := GetCapabilitiesDetailForModel("nvidia", "minimaxai/minimax-m3.1-flash")
		if !got.Tools || !got.Vision || !got.Reasoning {
			t.Errorf("tools/vision/reasoning = %v/%v/%v, want true/true/true",
				got.Tools, got.Vision, got.Reasoning)
		}
		if got.ThinkingFormat == nil || *got.ThinkingFormat != "openai" {
			t.Errorf("ThinkingFormat = %v, want openai", got.ThinkingFormat)
		}
		if got.ThinkingCanDisable {
			t.Errorf("ThinkingCanDisable = true, want false")
		}
		if got.ContextWindow != 262144 || got.MaxOutput != 131072 {
			t.Errorf("limits = %d/%d, want 262144/131072", got.ContextWindow, got.MaxOutput)
		}
	})

	t.Run("firecrawl scrape moved to v2", func(t *testing.T) {
		cfg, ok := KnownProviders["firecrawl"]
		if !ok {
			t.Fatal("firecrawl missing from KnownProviders")
		}
		if cfg.FetchURL != "https://api.firecrawl.dev/v2/scrape" {
			t.Errorf("FetchURL = %q, want v2/scrape", cfg.FetchURL)
		}
		if cfg.BaseURL != "https://api.firecrawl.dev/v2" {
			t.Errorf("BaseURL = %q, want v2", cfg.BaseURL)
		}
	})
}
