package providers

import "testing"

// TOTU AI (totu-ai.com) is an OpenAI-compatible NewAPI gateway from
// 9router-pro v0.5.109-pro.16. Same shape as every other BYOK gateway here:
// one bearer key, /v1/chat/completions, a live catalogue, and any id the
// account holds accepted, so the three seed rows are a hint.

func TestTotuProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["totu-ai"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'totu-ai'")
	}
	if cfg.BaseURL != "https://totu-ai.com/v1/chat/completions" {
		t.Errorf("totu-ai BaseURL = %q, want https://totu-ai.com/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("totu-ai auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
}

func TestTotuProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["totu-ai"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'totu-ai'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("totu-ai category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("totu-ai AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://totu-ai.com/v1/models" {
		t.Errorf("totu-ai modelsFetcher = %+v, want the live /v1/models catalogue", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("totu-ai must accept model ids the seed list does not carry")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("totu-ai must publish at least one service kind")
	}
}

func TestTotuProvider_Models(t *testing.T) {
	// The published prefix is what a client pastes, so the seed rows must
	// resolve under the alias spelling as well as under the id.
	for _, key := range []string{"totu-ai", "totu"} {
		models := GetProviderModels(key)
		for _, want := range []string{
			"openai/gpt-5",
			"anthropic/claude-opus-4.8",
			"google/gemini-3.6-flash",
		} {
			found := false
			for _, m := range models {
				if m == want {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("GetProviderModels(%q) is missing %q", key, want)
			}
		}
	}
	if got := ResolveAlias("totu"); got != "totu-ai" {
		t.Errorf("ResolveAlias(\"totu\") = %q, want totu-ai", got)
	}
}

func TestTotuProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("totu-ai"); got != "https://totu-ai.com/v1/models" {
		t.Errorf("ModelsListURL(\"totu-ai\") = %q, want https://totu-ai.com/v1/models", got)
	}
	if got := GetProviderAlias("totu-ai"); got != "totu-ai" {
		t.Errorf("GetProviderAlias(\"totu-ai\") = %q, want totu-ai", got)
	}
}
