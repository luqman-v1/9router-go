package chat

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

func TestFallbackForwardPreservesStrictAdditionalProperties(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read upstream request: %v", err)
		}
		if !strings.Contains(string(body), `"additionalProperties":false`) {
			t.Errorf("upstream request lost additionalProperties:false: %s", body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"ok","choices":[{"message":{"content":"done"}}]}`))
	}))
	defer upstream.Close()

	database, cleanup := setupChatTestDB(t)
	defer cleanup()
	seedConnDB(t, database, "custom-provider", "conn-strict-schema", "test-key", upstream.URL)
	h := NewChatHandler(db.NewRepo(database))
	body := []byte(`{"model":"custom-model","messages":[{"role":"user","content":"hi"}],"tools":[{"type":"function","function":{"name":"call_tool","strict":true,"parameters":{"type":"object","additionalProperties":false,"properties":{"a":{"type":"string"}},"required":["a"]}}}]}`)
	rec := httptest.NewRecorder()
	err := h.tryForwardWithConnection(forwardRequestParams{
		Ctx: context.Background(), W: rec, Provider: "custom-provider", Model: "custom-model",
		ConnectionID: "conn-strict-schema", ConnData: &ConnectionData{APIKey: "test-key", BaseURL: upstream.URL},
		Body: body, Endpoint: "/v1/chat/completions",
	})
	if err != nil {
		t.Fatalf("tryForwardWithConnection: %v", err)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("response status = %d, want %d; body: %s", rec.Code, http.StatusOK, rec.Body.String())
	}
}

func TestShouldSanitizeOpenAITools(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		cfg      *providers.ProviderConfig
		want     bool
	}{
		{
			name:     "Gemini OpenAI-compatible wire is sanitized",
			provider: "gemini",
			cfg:      &providers.ProviderConfig{Format: "gemini-openai"},
			want:     true,
		},
		{
			name:     "Responses wire keeps strict schema keywords regardless of provider id",
			provider: "muse",
			cfg:      &providers.ProviderConfig{Format: providers.FormatOpenAIResponses},
			want:     false,
		},
		{
			name:     "Responses custom node keeps strict schema keywords",
			provider: "openai-compatible-responses-123",
			cfg:      &providers.ProviderConfig{Format: providers.FormatOpenAIResponses},
			want:     false,
		},
		{
			name:     "OpenAI Chat Completions wire skips Gemini cleanup regardless of provider id",
			provider: "custom-provider",
			cfg:      &providers.ProviderConfig{Format: providers.FormatOpenAI},
			want:     false,
		},
		{
			name:     "Anthropic-compatible custom node does not use Gemini cleanup",
			provider: "anthropic-compatible-123",
			cfg:      &providers.ProviderConfig{Format: providers.FormatClaude},
			want:     false,
		},
		{
			name:     "nil config does not infer wire format from provider id",
			provider: "codex",
			cfg:      nil,
			want:     false,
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
