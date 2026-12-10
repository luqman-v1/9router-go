package providers

import "testing"

// Jev System One rides the opencode-go System One lane (upstream decolua/9router
// 78b84935). Two things make it reachable: the model is registered with kind
// "systemone" (so /v1/models files it on the System One list and off the LLM
// list), and opencode-go carries its own SystemoneURL — swapping the chat base
// URL's /chat/completions for /systemone would hit /inference/go/openai/v1/
// systemone, a path upstream does not serve.
func TestJevSystemOneOnOpenCodeGo(t *testing.T) {
	for _, key := range []string{"ocg", "opencode-go"} {
		if got := GetProviderModelKind(key, "jev-1.14"); got != "systemone" {
			t.Errorf("GetProviderModelKind(%q, jev-1.14) = %q, want systemone", key, got)
		}
	}
	cfg, ok := KnownProviders["opencode-go"]
	if !ok {
		t.Fatal("opencode-go missing from KnownProviders")
	}
	const want = "https://opencode.ai/inference/go/systemone/v1/systemone"
	if cfg.SystemoneURL != want {
		t.Errorf("opencode-go SystemoneURL = %q, want %q", cfg.SystemoneURL, want)
	}
	if cfg.BaseURL == want {
		t.Error("SystemoneURL must stay distinct from the chat BaseURL")
	}
}

// jev-1.13 stays where it was: the new row must not move the existing oc/ocz
// registrations to the opencode-go lane.
func TestJev13UnchangedByJev14Registration(t *testing.T) {
	for _, tc := range []struct{ key, model string }{
		{"oc", "jev-1.13-free"},
		{"ocz", "jev-1.13"},
		{"ocz", "jev-1.13-free"},
	} {
		if got := GetProviderModelKind(tc.key, tc.model); got != "systemone" {
			t.Errorf("GetProviderModelKind(%q, %q) = %q, want systemone", tc.key, tc.model, got)
		}
	}
	if got := GetProviderModelKind("ocg", "jev-1.13"); got == "systemone" {
		t.Error("jev-1.13 must not resolve on the opencode-go lane")
	}
}
