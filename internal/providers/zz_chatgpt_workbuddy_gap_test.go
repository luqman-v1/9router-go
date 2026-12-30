package providers

import "testing"

// RED: upstream decolua/9router 91c02d64 adds the ChatGPT plan (SIWC) and
// WorkBuddy (Tencent) providers. This fork registers neither, so every layer
// below is missing.
func TestChatGptPlanProviderKnown(t *testing.T) {
	cfg, ok := KnownProviders["chatgpt"]
	if !ok {
		t.Fatalf("KnownProviders has no \"chatgpt\" entry (upstream 91c02d64)")
	}
	if cfg.BaseURL != "https://api.openai.com/v1/responses" {
		t.Errorf("chatgpt BaseURL = %q, want https://api.openai.com/v1/responses", cfg.BaseURL)
	}
	if cfg.AuthHeader != "Authorization" || cfg.AuthScheme != "bearer" {
		t.Errorf("chatgpt auth = %q/%q", cfg.AuthHeader, cfg.AuthScheme)
	}
	if cfg.StaticHeaders["User-Agent"] != "9Router" {
		t.Errorf("chatgpt User-Agent = %q, want 9Router", cfg.StaticHeaders["User-Agent"])
	}
	if meta, ok := ProviderRegistry["chatgpt"]; !ok || meta.Category != CategoryOAuth {
		t.Errorf("ProviderRegistry chatgpt = %+v, ok=%v", meta, ok)
	}
}

func TestWorkBuddyProviderKnown(t *testing.T) {
	cfg, ok := KnownProviders["workbuddy"]
	if !ok {
		t.Fatalf("KnownProviders has no \"workbuddy\" entry (upstream 91c02d64)")
	}
	if cfg.BaseURL != "https://www.workbuddy.ai/v2/chat/completions" {
		t.Errorf("workbuddy BaseURL = %q, want https://www.workbuddy.ai/v2/chat/completions", cfg.BaseURL)
	}
	if cfg.StaticHeaders["X-IDE-Type"] != "WorkBuddy" {
		t.Errorf("workbuddy X-IDE-Type = %q, want WorkBuddy", cfg.StaticHeaders["X-IDE-Type"])
	}
	if meta, ok := ProviderRegistry["workbuddy"]; !ok || meta.Category != CategoryOAuth {
		t.Errorf("ProviderRegistry workbuddy = %+v, ok=%v", meta, ok)
	}
}

func TestChatGptAliasesResolve(t *testing.T) {
	for _, alias := range []string{"cgt", "chatgpt-plan", "wb", "work-buddy"} {
		if got := ResolveAlias(alias); got != "chatgpt" && got != "workbuddy" {
			t.Errorf("ResolveAlias(%q) = %q, want chatgpt or workbuddy", alias, got)
		}
	}
}

func TestChatGptPlanModelSeeds(t *testing.T) {
	want := []string{
		"gpt-6.2-sol", "gpt-6.2-astra", "gpt-6.1-sol", "gpt-6.1-terra",
		"gpt-6-sol", "gpt-6-astra", "gpt-6-luna",
		"gpt-5.6-sol", "gpt-5.6-terra", "gpt-5.6-luna",
	}
	ids := GetProviderModels("chatgpt")
	if len(ids) == 0 {
		t.Fatalf("chatgpt has no seeded models")
	}
	have := make(map[string]bool, len(ids))
	for _, id := range ids {
		have[id] = true
	}
	for _, id := range want {
		if !have[id] {
			t.Errorf("chatgpt model %s missing from seeds", id)
		}
	}
}
