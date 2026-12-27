package providers

import "testing"

func TestKadoProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["kado"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'kado'")
	}
	if cfg.BaseURL != "https://api.kado.so/v1/chat/completions" {
		t.Errorf("kado BaseURL = %q, want https://api.kado.so/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("kado auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
	if cfg.ThinkingFormat != "openai" {
		t.Errorf("kado ThinkingFormat = %q, want openai (reasoning_effort lane)", cfg.ThinkingFormat)
	}
}

func TestKadoProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["kado"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'kado'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("kado category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("kado AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.Website != "https://kado.so" {
		t.Errorf("kado Website = %q, want https://kado.so", meta.Website)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.kado.so/v1/models" {
		t.Errorf("kado modelsFetcher = %+v, want https://api.kado.so/v1/models", meta.ModelsFetcher)
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("kado must publish at least one service kind")
	}
}

func TestKadoProvider_Models(t *testing.T) {
	models := GetProviderModels("kado")
	found := false
	for _, m := range models {
		if m == "kado" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("GetProviderModels(\"kado\") is missing %q: %v", "kado", models)
	}
}

func TestKadoProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("kado"); got != "https://api.kado.so/v1/models" {
		t.Errorf("ModelsListURL(\"kado\") = %q, want https://api.kado.so/v1/models", got)
	}
	if got := GetProviderAlias("kado"); got != "kado" {
		t.Errorf("GetProviderAlias(\"kado\") = %q, want kado", got)
	}
}

func TestKadoProvider_Caps(t *testing.T) {
	detail := GetCapabilitiesDetailForModel("kado", "kado")
	if detail.ContextWindow != 128000 {
		t.Errorf("kado context window = %d, want 128000 (vendor-published 128K, kado.so docs)", detail.ContextWindow)
	}
	if detail.MaxOutput != 16384 {
		t.Errorf("kado max output = %d, want 16384 (documented default output budget)", detail.MaxOutput)
	}
	if !detail.Vision {
		t.Error("kado must advertise vision (image_url probed live 2026-12-27)")
	}
	if !detail.Reasoning {
		t.Error("kado must advertise reasoning (reasoning_effort probed live 2026-12-27)")
	}
}
