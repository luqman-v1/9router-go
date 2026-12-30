package app_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/app"
)

// TestIdempotencyKeyDeduplicatesWrites is the OmniRoute idempotency contract
// (src/lib/idempotencyLayer.ts) proven end to end on the real router: a second
// write carrying the same idempotency key inside the replay window is answered
// from the stored response, and the provider is called once.
//
// It fails on origin/main — two writes with the key `idem-1` produce two
// upstream calls there, because nothing reads the header.
func TestIdempotencyKeyDeduplicatesWrites(t *testing.T) {
	repo := openWiringRepo(t)
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("disable dashboard login: %v", err)
	}
	if err := repo.CreateApiKey("k1", "sk-idem", "idem", ""); err != nil {
		t.Fatalf("CreateApiKey: %v", err)
	}

	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"cmpl-1","object":"chat.completion","created":1700000000,"model":"upstream-model","choices":[{"index":0,"message":{"role":"assistant","content":"upstream reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":11,"completion_tokens":7,"total_tokens":18}}`)
	}))
	defer upstream.Close()

	priority := 1
	if err := repo.CreateProviderConnectionFull(context.Background(), "conn-ds", "deepseek", "apikey",
		"DeepSeek", &priority, fmt.Sprintf(`{"apiKey":"sk-up","baseUrl":%q}`, upstream.URL+"/chat/completions")); err != nil {
		t.Fatalf("CreateProviderConnectionFull: %v", err)
	}

	ts := app.ProvideTokenSaverConfig(repo, app.CLIParams{})
	router, _, err := app.ProvideRouter(repo, ts)
	if err != nil {
		t.Fatalf("ProvideRouter: %v", err)
	}

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"deepseek/deepseek-chat","messages":[{"role":"user","content":"hi"}]}`))
		req.Header.Set("Authorization", "Bearer sk-idem")
		req.Header.Set("Idempotency-Key", "idem-1")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}

	first := post()
	if first.Code != http.StatusOK {
		t.Fatalf("first write: code %d body %s", first.Code, first.Body.String())
	}
	second := post()
	if second.Code != http.StatusOK {
		t.Fatalf("second write: code %d body %s", second.Code, second.Body.String())
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("upstream calls = %d, want 1: the second write was not answered from the stored response", got)
	}
	if first.Body.String() != second.Body.String() {
		t.Fatalf("replayed body %q, want %q", second.Body.String(), first.Body.String())
	}
}
