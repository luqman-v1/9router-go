package executor

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

// slowHeaderServer holds response headers past the base client's bound, then
// answers a valid completion. Production shape: NVIDIA NIM screens request
// media BEFORE emitting response headers, for streaming and buffered requests
// alike, so the lane's time-to-first-header legitimately runs minutes.
func slowHeaderServer(t *testing.T, hold time.Duration) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(hold)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"id":"c1","choices":[{"index":0,"message":{"role":"assistant","content":"blue"},"finish_reason":"stop"}]}`))
	}))
}

// TestForwardNvidia_WaitsThroughSlowResponseHeaders pins the NIM lane's header
// wait (#3019): NIM screens request media before emitting response headers, so
// the shared transport bound (DefaultResponseHeaderTimeout, 2 minutes in
// production) killed every slow-screening request with a router-issued 502 —
// "http2: timeout awaiting response headers" — while upstream
// decolua/9router, whose proxyFetch.js configures no headersTimeout, still
// waits on undici's 300s default. The nvidia lane gets its own wait
// (NVIDIA_RESPONSE_HEADERS_TIMEOUT_MS, default 5 minutes), the same escape
// hatch the MiniMax Code lanes use. Production numbers are compressed ~20x
// here: a 100ms base bound against an upstream that holds headers for 400ms.
func TestForwardNvidia_WaitsThroughSlowResponseHeaders(t *testing.T) {
	srv := slowHeaderServer(t, 400*time.Millisecond)
	defer srv.Close()

	t.Setenv("NVIDIA_RESPONSE_HEADERS_TIMEOUT_MS", "5000")

	rec := httptest.NewRecorder()
	err := ForwardNvidia(rec, &Request{
		Ctx:      t.Context(),
		Client:   &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 100 * time.Millisecond}},
		Config:   &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		APIKey:   "k",
		Provider: "nvidia",
		Body:     []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
	})
	if err != nil {
		t.Fatalf("ForwardNvidia should wait through the lane's header window, got: %v", err)
	}
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "blue") {
		t.Fatalf("status=%d body=%s, want 200 carrying the upstream answer", rec.Code, rec.Body.String())
	}
}

// The override is scoped to the nvidia lane: another provider riding the
// generic OpenAI executor keeps the base client's own bound and still fails
// fast on a silent upstream.
func TestForwardOpenAI_OtherProvidersKeepBaseHeaderBound(t *testing.T) {
	srv := slowHeaderServer(t, 400*time.Millisecond)
	defer srv.Close()

	t.Setenv("NVIDIA_RESPONSE_HEADERS_TIMEOUT_MS", "5000")

	rec := httptest.NewRecorder()
	err := ForwardOpenAI(rec, &Request{
		Ctx:      t.Context(),
		Client:   &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 100 * time.Millisecond}},
		Config:   &providers.ProviderConfig{BaseURL: srv.URL + "/chat/completions"},
		APIKey:   "k",
		Provider: "groq",
		Body:     []byte(`{"model":"m","messages":[{"role":"user","content":"hi"}]}`),
	})
	if err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
		t.Fatalf("non-nvidia provider should still die on the base header bound, got err=%v", err)
	}
}
