package providers

import "testing"

func TestNodecodeProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["nodecode"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'nodecode'")
	}
	if cfg.BaseURL != "https://api.nodecode.ai/v1/chat/completions" {
		t.Errorf("nodecode BaseURL = %q, want https://api.nodecode.ai/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("nodecode auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
}

func TestNodecodeProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["nodecode"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'nodecode'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("nodecode category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("nodecode AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.Website != "https://nodecode.ai/cyber" {
		t.Errorf("nodecode Website = %q, want https://nodecode.ai/cyber", meta.Website)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.nodecode.ai/v1/models" {
		t.Errorf("nodecode modelsFetcher = %+v, want https://api.nodecode.ai/v1/models", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("nodecode must accept passthrough model ids")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("nodecode must publish at least one service kind")
	}
}

func TestNodecodeProvider_Models(t *testing.T) {
	models := GetProviderModels("nodecode")
	found := false
	for _, m := range models {
		if m == "nodecode-cyber-v1" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("GetProviderModels(\"nodecode\") is missing \"nodecode-cyber-v1\": %v", models)
	}
}

func TestNodecodeProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("nodecode"); got != "https://api.nodecode.ai/v1/models" {
		t.Errorf("ModelsListURL(\"nodecode\") = %q, want https://api.nodecode.ai/v1/models", got)
	}
	if got := GetProviderAlias("nodecode"); got != "nodecode" {
		t.Errorf("GetProviderAlias(\"nodecode\") = %q, want nodecode", got)
	}
}
