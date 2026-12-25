package providers

import "testing"

func TestMartLLMProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["martllm"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'martllm'")
	}
	if cfg.BaseURL != "https://api.martllm.com/v1/chat/completions" {
		t.Errorf("martllm BaseURL = %q, want https://api.martllm.com/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("martllm auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
	if got := ThinkingFormatFor("martllm"); got != "openai" {
		t.Errorf("ThinkingFormatFor(\"martllm\") = %q, want openai", got)
	}
}

func TestMartLLMProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["martllm"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'martllm'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("martllm category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("martllm AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.Website != "https://martllm.com" {
		t.Errorf("martllm Website = %q, want https://martllm.com", meta.Website)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.martllm.com/v1/models" {
		t.Errorf("martllm modelsFetcher = %+v, want https://api.martllm.com/v1/models", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("martllm must accept passthrough model ids")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("martllm must publish at least one service kind")
	}
}

func TestMartLLMProvider_Models(t *testing.T) {
	models := GetProviderModels("martllm")
	for _, want := range []string{"deepseek/deepseek-v4.1-flash", "z-ai/glm-5.3"} {
		found := false
		for _, m := range models {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("GetProviderModels(\"martllm\") is missing %q: %v", want, models)
		}
	}
}

func TestMartLLMProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("martllm"); got != "https://api.martllm.com/v1/models" {
		t.Errorf("ModelsListURL(\"martllm\") = %q, want https://api.martllm.com/v1/models", got)
	}
	if got := GetProviderAlias("martllm"); got != "martllm" {
		t.Errorf("GetProviderAlias(\"martllm\") = %q, want martllm", got)
	}
}
