package providers

import "testing"

func TestHopscotchProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["hopscotch"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'hopscotch'")
	}
	if cfg.BaseURL != "https://api.hopscotchlabs.ai/v1/chat/completions" {
		t.Errorf("hopscotch BaseURL = %q, want https://api.hopscotchlabs.ai/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("hopscotch auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
}

func TestHopscotchProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["hopscotch"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'hopscotch'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("hopscotch category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("hopscotch AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.Website != "https://hopscotchlabs.ai" {
		t.Errorf("hopscotch Website = %q, want https://hopscotchlabs.ai", meta.Website)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.hopscotchlabs.ai/v1/models" {
		t.Errorf("hopscotch modelsFetcher = %+v, want https://api.hopscotchlabs.ai/v1/models", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("hopscotch must accept passthrough model ids")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("hopscotch must publish at least one service kind")
	}
}

func TestHopscotchProvider_Models(t *testing.T) {
	models := GetProviderModels("hopscotch")
	for _, want := range []string{"z-ai/glm-5.3", "google-aistudio/gemini-4-neon"} {
		found := false
		for _, m := range models {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("GetProviderModels(\"hopscotch\") is missing %q: %v", want, models)
		}
	}
}

// §3.E gate: seed models must resolve a real window via
// GetCapabilitiesDetailForModel, never the 128k substring floor. Values are
// the resolved ones (feed discloses glm-5.3 1M/128k, gemini-4-neon 1M/64k):
// under the feed figure is safe, over would budget past the upstream limit.
func TestHopscotchProvider_ContextWindows(t *testing.T) {
	for _, tt := range []struct {
		model       string
		window, out int
	}{
		{"z-ai/glm-5.3", 1000000, 128000},
		{"google-aistudio/gemini-4-neon", 1000000, 65536},
	} {
		d := GetCapabilitiesDetailForModel("hopscotch", tt.model)
		if d.ContextWindow != tt.window || d.MaxOutput != tt.out {
			t.Errorf("hopscotch %s resolved %d/%d, want %d/%d", tt.model, d.ContextWindow, d.MaxOutput, tt.window, tt.out)
		}
		if !d.Tools {
			t.Errorf("hopscotch %s must support tools", tt.model)
		}
	}
}

func TestHopscotchProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("hopscotch"); got != "https://api.hopscotchlabs.ai/v1/models" {
		t.Errorf("ModelsListURL(\"hopscotch\") = %q, want https://api.hopscotchlabs.ai/v1/models", got)
	}
	if got := GetProviderAlias("hopscotch"); got != "hopscotch" {
		t.Errorf("GetProviderAlias(\"hopscotch\") = %q, want hopscotch", got)
	}
}
