package providers

import "testing"

// Upstream parity decolua/9router d661a58a ("feat(google-ai-plan): re-enable
// provider and add Flash-Lite capabilities") + 61d3e1b3 (usage flag): the
// Google AI Ultra plan provider must be catalogued with its real transport
// values and its Flash-Lite capability row.

func TestGoogleAiPlanRegistered(t *testing.T) {
	meta, ok := ProviderRegistry["google-ai-plan"]
	if !ok {
		t.Fatal("provider registry has no google-ai-plan entry")
	}
	if meta.Name != "Google AI Ultra" || meta.Alias != "gaip" {
		t.Errorf("name/alias = %q/%q, want Google AI Ultra/gaip", meta.Name, meta.Alias)
	}
	if meta.Category != CategoryOAuth {
		t.Errorf("category = %q, want oauth", meta.Category)
	}
	if !meta.Usage {
		t.Error("Usage flag not set: the plan's per-model quota must show on the usage page")
	}
	if meta.Website != "https://ai.dev/connect" {
		t.Errorf("website = %q, want https://ai.dev/connect", meta.Website)
	}
	if meta.Notice == nil || meta.Notice.SignupURL != "https://ai.dev/ultra" {
		t.Errorf("notice = %+v, want signupUrl https://ai.dev/ultra", meta.Notice)
	}
	if got := RegistryAliases["google-ai-plan"]; got != "gaip" {
		t.Errorf("RegistryAliases[google-ai-plan] = %q, want gaip", got)
	}
	if got := ProviderAliasMap["gaip"]; got != "google-ai-plan" {
		t.Errorf("ProviderAliasMap[gaip] = %q, want google-ai-plan", got)
	}
}

func TestGoogleAiPlanTransport(t *testing.T) {
	cfg, ok := KnownProviders["google-ai-plan"]
	if !ok {
		t.Fatal("KnownProviders has no google-ai-plan entry")
	}
	if cfg.BaseURL != "https://generativelanguage.googleapis.com/v1beta" {
		t.Errorf("BaseURL = %q, want https://generativelanguage.googleapis.com/v1beta", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("auth = %q %q, want Authorization bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
	if cfg.StaticHeaders["User-Agent"] != "opencode/2.5.1" {
		t.Errorf("User-Agent = %q, want opencode/2.5.1", cfg.StaticHeaders["User-Agent"])
	}
}

func TestGoogleAiPlanModels(t *testing.T) {
	want := []string{
		"gemini-4-hydrogen", "gemini-4-neon", "gemini-4-carbon",
		"gemini-3.5-flash-lite", "gemini-flash-lite-latest",
	}
	for _, key := range []string{"google-ai-plan", "gaip"} {
		got := GetProviderModels(key)
		for _, m := range want {
			found := false
			for _, g := range got {
				if g == m {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("GetProviderModels(%q) is missing %q", key, m)
			}
		}
	}
}

func TestGoogleAiPlanFlashLiteCaps(t *testing.T) {
	InvalidateCapabilitiesCache()
	caps := GetCapabilitiesForModel("google-ai-plan", "gemini-flash-lite-latest")
	if !caps.Vision || !caps.AudioInput || !caps.VideoInput || !caps.Reasoning || !caps.Search {
		t.Errorf("flash-lite modalities = %+v, want vision/audio/video/reasoning/search all on", caps)
	}
	if caps.ThinkingFormat != "gemini-level" {
		t.Errorf("thinkingFormat = %q, want gemini-level", caps.ThinkingFormat)
	}
	if caps.CanDisableThinking() {
		t.Error("thinkingCanDisable = true, want false (thinking is always on)")
	}
	d := GetCapabilitiesDetailForModel("google-ai-plan", "gemini-flash-lite-latest")
	if d.ContextWindow != 1048576 || d.MaxOutput != 65536 {
		t.Errorf("window = %d/%d, want 1048576/65536", d.ContextWindow, d.MaxOutput)
	}
}
