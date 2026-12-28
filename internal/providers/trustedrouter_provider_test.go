package providers

import "testing"

func TestTrustedRouterProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["trustedrouter"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'trustedrouter'")
	}
	if cfg.BaseURL != "https://api.trustedrouter.com/v1/chat/completions" {
		t.Errorf("trustedrouter BaseURL = %q, want https://api.trustedrouter.com/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("trustedrouter auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
	if got := ThinkingFormatFor("trustedrouter"); got != "openai" {
		t.Errorf("ThinkingFormatFor(\"trustedrouter\") = %q, want openai", got)
	}
}

func TestTrustedRouterProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["trustedrouter"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'trustedrouter'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("trustedrouter category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("trustedrouter AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.Website != "https://trustedrouter.com" {
		t.Errorf("trustedrouter Website = %q, want https://trustedrouter.com", meta.Website)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.trustedrouter.com/v1/models" {
		t.Errorf("trustedrouter modelsFetcher = %+v, want https://api.trustedrouter.com/v1/models", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("trustedrouter must accept passthrough model ids")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("trustedrouter must publish at least one service kind")
	}
}

func TestTrustedRouterProvider_Models(t *testing.T) {
	models := GetProviderModels("trustedrouter")
	for _, want := range []string{"deepseek/deepseek-v4-flash", "anthropic/claude-opus-5.6", "openai/gpt-5.6-sol"} {
		found := false
		for _, m := range models {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("GetProviderModels(\"trustedrouter\") is missing %q: %v", want, models)
		}
	}
}

func TestTrustedRouterProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("trustedrouter"); got != "https://api.trustedrouter.com/v1/models" {
		t.Errorf("ModelsListURL(\"trustedrouter\") = %q, want https://api.trustedrouter.com/v1/models", got)
	}
	if got := GetProviderAlias("trustedrouter"); got != "trustedrouter" {
		t.Errorf("GetProviderAlias(\"trustedrouter\") = %q, want trustedrouter", got)
	}
}

// Limits are the ones GET /v1/models publishes for each seeded id.
func TestTrustedRouterProvider_TokenLimits(t *testing.T) {
	limits := map[string][2]int{
		"deepseek/deepseek-v4-flash":   {1048576, 393216},
		"deepseek/deepseek-v4.1-flash": {1048576, 943718},
		"anthropic/claude-opus-5.6":    {1000000, 128000},
		"anthropic/claude-sonnet-5.6":  {1000000, 128000},
		"openai/gpt-5.6-sol":           {1050000, 128000},
		"openai/gpt-5.4-mini":          {400000, 128000},
		"google/gemini-3.8-flash":      {1048576, 65536},
		"z-ai/glm-5.4":                 {1048576, 131072},
		"moonshotai/kimi-k3.1-pro":     {1048576, 943718},
		"qwen/qwen3.8-max":             {1000000, 131072},
		"minimax/minimax-m4":           {1048576, 262144},
	}
	models := GetProviderModels("trustedrouter")
	if len(models) != len(limits) {
		t.Errorf("seed has %d models, the limit table has %d", len(models), len(limits))
	}
	for _, model := range models {
		detail := GetCapabilitiesDetailForModel("trustedrouter", model)
		if got := [2]int{detail.ContextWindow, detail.MaxOutput}; got != limits[model] {
			t.Errorf("trustedrouter/%s resolves to %v, want %v", model, got, limits[model])
		}
	}
}
