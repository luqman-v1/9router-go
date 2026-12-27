package providers

import "testing"

func TestScrokroadProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["scrokroad"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'scrokroad'")
	}
	if cfg.BaseURL != "https://api.scrokroad.com/v1/chat/completions" {
		t.Errorf("scrokroad BaseURL = %q, want https://api.scrokroad.com/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("scrokroad auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
}

func TestScrokroadProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["scrokroad"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'scrokroad'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("scrokroad category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("scrokroad AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.Website != "https://scrokroad.com" {
		t.Errorf("scrokroad Website = %q, want https://scrokroad.com", meta.Website)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.scrokroad.com/v1/models" {
		t.Errorf("scrokroad modelsFetcher = %+v, want https://api.scrokroad.com/v1/models", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("scrokroad must accept passthrough model ids")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("scrokroad must publish at least one service kind")
	}
}

func TestScrokroadProvider_Models(t *testing.T) {
	models := GetProviderModels("scrokroad")
	for _, want := range []string{"deepseek-v4.1-flash", "glm-5.3-flash-uncensored", "glm-5.4-uncensored", "kimi-k3.1-pro"} {
		found := false
		for _, m := range models {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("GetProviderModels(\"scrokroad\") is missing %q: %v", want, models)
		}
	}
}

func TestScrokroadProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("scrokroad"); got != "https://api.scrokroad.com/v1/models" {
		t.Errorf("ModelsListURL(\"scrokroad\") = %q, want https://api.scrokroad.com/v1/models", got)
	}
	if got := GetProviderAlias("scrokroad"); got != "scrokroad" {
		t.Errorf("GetProviderAlias(\"scrokroad\") = %q, want scrokroad", got)
	}
}

// Every seed model must resolve to the 1M window the provider's own feed states, not the substring floor.
func TestScrokroadProvider_ContextWindows(t *testing.T) {
	for _, model := range GetProviderModels("scrokroad") {
		if got := GetCapabilitiesDetailForModel("scrokroad", model).ContextWindow; got < 1_000_000 {
			t.Errorf("scrokroad/%s resolves to a %d-token window, want at least 1000000", model, got)
		}
	}
}
