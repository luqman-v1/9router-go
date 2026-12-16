package chat

import (
	"testing"

	"9router/proxy/internal/providers"
)

// TestMultimodalPathOpenRouterSpeech pins that an OpenRouter speech request
// resolves to the /audio/speech endpoint rather than the chat lane (upstream
// decolua/9router@689b2138): the chat lane rejects speech models.
func TestMultimodalPathOpenRouterSpeech(t *testing.T) {
	cfg := providers.KnownProviders["openrouter"]
	got := multimodalPath(&cfg, "/audio/speech")
	if got != "https://openrouter.ai/api/v1/audio/speech" {
		t.Errorf("multimodalPath(openrouter, /audio/speech) = %q, want the speech endpoint", got)
	}
}
