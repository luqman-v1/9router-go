package providers

import "testing"

func TestSidehopProvider_Config(t *testing.T) {
	cfg, ok := KnownProviders["sidehop"]
	if !ok {
		t.Fatal("expected KnownProviders to contain 'sidehop'")
	}
	if cfg.BaseURL != "https://api.sidehop.com/v1/chat/completions" {
		t.Errorf("sidehop BaseURL = %q, want https://api.sidehop.com/v1/chat/completions", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("sidehop auth = %s/%s, want Authorization/bearer", cfg.AuthHeader, cfg.AuthScheme)
	}
}

func TestSidehopProvider_Registry(t *testing.T) {
	meta, ok := ProviderRegistry["sidehop"]
	if !ok {
		t.Fatal("expected ProviderRegistry to contain 'sidehop'")
	}
	if meta.Category != CategoryAPIKey {
		t.Errorf("sidehop category = %q, want %q", meta.Category, CategoryAPIKey)
	}
	if meta.AuthType != "apikey" {
		t.Errorf("sidehop AuthType = %q, want apikey", meta.AuthType)
	}
	if meta.Website != "https://sidehop.com" {
		t.Errorf("sidehop Website = %q, want https://sidehop.com", meta.Website)
	}
	if meta.ModelsFetcher == nil || meta.ModelsFetcher.URL != "https://api.sidehop.com/v1/models" {
		t.Errorf("sidehop modelsFetcher = %+v, want https://api.sidehop.com/v1/models", meta.ModelsFetcher)
	}
	if !meta.PassthroughModels {
		t.Error("sidehop must accept passthrough model ids")
	}
	if len(meta.ServiceKinds) == 0 {
		t.Error("sidehop must publish at least one service kind")
	}
	if got := GetProviderAlias("sidehop"); got != "sidehop" {
		t.Errorf("GetProviderAlias(\"sidehop\") = %q, want sidehop", got)
	}
}

func TestSidehopProvider_Models(t *testing.T) {
	models := GetProviderModels("sidehop")
	for _, want := range []string{"glm-5.3", "gpt-oss-20b", "kimi-k3.1-pro-abliterated"} {
		found := false
		for _, m := range models {
			if m == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("GetProviderModels(\"sidehop\") is missing %q: %v", want, models)
		}
	}
}

func TestSidehopProvider_LiveCatalog(t *testing.T) {
	if got := ModelsListURL("sidehop"); got != "https://api.sidehop.com/v1/models" {
		t.Errorf("ModelsListURL(\"sidehop\") = %q, want https://api.sidehop.com/v1/models", got)
	}
}

// Windows and tool support come from GET https://api.sidehop.com/v1/models.
func TestSidehopProvider_Capabilities(t *testing.T) {
	cases := []struct {
		model  string
		window int
		tools  bool
	}{
		{"glm-5.3", 1048576, true},
		{"deepseek-v3.2", 163840, true},
		{"gpt-oss-20b", 131072, true},
		{"glm-4.7-flash-heretic", 200000, true},
		{"venice-uncensored-1.2", 128000, false},
		{"gemma-4-26b-a4b-uncensored", 262144, false},
	}
	for _, tc := range cases {
		caps := GetCapabilitiesForModel("sidehop", tc.model)
		if caps.ContextWindow != tc.window {
			t.Errorf("sidehop/%s ContextWindow = %d, want %d", tc.model, caps.ContextWindow, tc.window)
		}
		if caps.Tools != tc.tools {
			t.Errorf("sidehop/%s Tools = %v, want %v", tc.model, caps.Tools, tc.tools)
		}
	}
}
