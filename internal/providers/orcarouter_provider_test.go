package providers

import "testing"

// OrcaRouter (api.orcarouter.ai) is an OpenAI-compatible BYOK aggregator from
// 9router-pro v0.5.109-pro.16. It lives in the same shape as every other
// gateway: one bearer key, /v1/chat/completions, a live /v1/models catalogue
// and any prefixed model id accepted (upstream passthroughModels), so the
// seed rows are a hint rather than a catalogue.

func TestOrcaRouterProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["orcarouter"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'orcarouter'")
	}
	if cfg.BaseURL != "https://api.orcarouter.ai/v1/chat/completions" {
		t.Errorf("orcarouter BaseURL = %q, want https://api.orcarouter.ai/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("orcarouter auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
}

func TestOrcaRouterProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["orcarouter"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'orcarouter'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("orcarouter category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("orcarouter AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.orcarouter.ai/v1/models" {
		t.Errorf("orcarouter modelsFetcher = %+v, want the live /v1/models catalogue", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("orcarouter must accept model ids the seed list does not carry")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("orcarouter must publish at least one service kind")
	}
}

func TestOrcaRouterProvider_Models(t *testing.T) {
	// The published prefix is what a client pastes, so the seed rows must
	// resolve under it as well as under the id.
	for _, key := range []string{"orcarouter", "orca"} {
		models := GetProviderModels(key)
		for _, want := range []string{
			"openai/gpt-5",
			"openai/gpt-4o-mini",
			"anthropic/claude-fable-5",
			"anthropic/claude-opus-4.8",
			"google/gemini-3.6-flash",
			"deepseek/deepseek-chat",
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
	if got := ResolveAlias("orca"); got != "orcarouter" {
		t.Errorf("ResolveAlias(\"orca\") = %q, want orcarouter", got)
	}
}

func TestOrcaRouterProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("orcarouter"); got != "https://api.orcarouter.ai/v1/models" {
		t.Errorf("ModelsListURL(\"orcarouter\") = %q, want https://api.orcarouter.ai/v1/models", got)
	}
	if got := GetProviderAlias("orcarouter"); got != "orcarouter" {
		t.Errorf("GetProviderAlias(\"orcarouter\") = %q, want orcarouter", got)
	}
}
