package media

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/providers"
)

// The gateway's own key and the caller's cookies belong to the 9router client,
// not to the upstream media provider. A provider that authenticates on a
// different header must not receive them.
func TestMediaForwardDropsClientCredentials(t *testing.T) {
	var authHeader string
	var cookie string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authHeader = r.Header.Get("Authorization")
		cookie = r.Header.Get("Cookie")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"created":1}`))
	}))
	defer upstream.Close()

	original := providers.KnownProviders["openai"]
	cfg := original
	cfg.AuthHeader = "xi-api-key"
	cfg.AuthScheme = "raw"
	cfg.ImageURL = upstream.URL
	providers.KnownProviders["openai"] = cfg
	defer func() { providers.KnownProviders["openai"] = original }()

	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	seedOpenAIConn(t, database, upstream.URL)

	req := httptest.NewRequest("POST", "/v1/images/generations", strings.NewReader(`{"model":"openai/dall-e-3","prompt":"a cat"}`))
	req.Header.Set("Authorization", "Bearer gateway-key")
	req.Header.Set("Cookie", "session=gateway-session")
	rec := httptest.NewRecorder()

	newTestMediaHandler(db.NewRepo(database)).HandleImages(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if authHeader != "" {
		t.Errorf("gateway Authorization reached upstream: %q", authHeader)
	}
	if cookie != "" {
		t.Errorf("client Cookie reached upstream: %q", cookie)
	}
}
