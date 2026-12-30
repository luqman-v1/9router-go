package providers

import "testing"

func TestAtlaraProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["atlara"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'atlara'")
	}
	if cfg.BaseURL != "https://api.atlara.ai/v1/chat/completions" {
		t.Errorf("atlara BaseURL = %q, want https://api.atlara.ai/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("atlara auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
}

func TestAtlaraProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["atlara"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'atlara'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("atlara category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("atlara AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.Website != "https://atlara.ai" {
		t.Errorf("atlara Website = %q, want https://atlara.ai", meta.Website)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.atlara.ai/v1/models" {
		t.Errorf("atlara modelsFetcher = %+v, want https://api.atlara.ai/v1/models", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("atlara must accept passthrough model ids")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("atlara must publish at least one service kind")
	}
}

func TestAtlaraProvider_Models(t *testing.T) {
	models := GetProviderModels("atlara")
	for _, want := range []string{"DeepSeek-V4.1-Flash", "GLM-5.3"} {
		found := false
		for _, m := range models {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("GetProviderModels(\"atlara\") is missing %q: %v", want, models)
		}
	}
}

func TestAtlaraProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("atlara"); got != "https://api.atlara.ai/v1/models" {
		t.Errorf("ModelsListURL(\"atlara\") = %q, want https://api.atlara.ai/v1/models", got)
	}
	if got := GetProviderAlias("atlara"); got != "atlara" {
		t.Errorf("GetProviderAlias(\"atlara\") = %q, want atlara", got)
	}
}
