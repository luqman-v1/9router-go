package chat

import (
	"testing"

	"9router/proxy/internal/providers"
)

func TestShouldSanitizeOpenAITools(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		cfg      *providers.ProviderConfig
		want     bool
	}{
		{
			name:     "codex skips Gemini sanitization to preserve additionalProperties",
			provider: "codex",
			cfg:      &providers.ProviderConfig{Format: "openai-responses"},
			want:     false,
		},
		{
			name:     "openai skips Gemini sanitization",
			provider: "openai",
			cfg:      &providers.ProviderConfig{Format: "openai"},
			want:     false,
		},
		{
			name:     "openai-responses format skips Gemini sanitization",
			provider: "azure-openai",
			cfg:      &providers.ProviderConfig{Format: "openai-responses"},
			want:     false,
		},
		{
			name:     "gemini-openai runs sanitization",
			provider: "gemini",
			cfg:      &providers.ProviderConfig{Format: "gemini-openai"},
			want:     true,
		},
		{
			name:     "opencode keeps sanitization",
			provider: "opencode",
			cfg:      &providers.ProviderConfig{Format: "openai"},
			want:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldSanitizeOpenAITools(tc.provider, tc.cfg); got != tc.want {
				t.Fatalf("shouldSanitizeOpenAITools(%q, %+v) = %v, want %v", tc.provider, tc.cfg, got, tc.want)
			}
		})
	}
}
