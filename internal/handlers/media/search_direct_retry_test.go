package media

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/models"
	"9router/proxy/internal/providers"
)

type countingDirectTransport struct {
	hits atomic.Int32
}

func (c *countingDirectTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.hits.Add(1)
	return nil, errors.New("direct retry must not be called for proxy-assigned connection")
}

func TestSearchDirectRetry_RespectsProxyAssignment(t *testing.T) {
	database, cleanup := setupMultimodalTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	h := newTestMediaHandler(repo)

	direct := &countingDirectTransport{}
	origDirect := directHTTPClient
	directHTTPClient = &http.Client{Transport: direct}
	t.Cleanup(func() { directHTTPClient = origDirect })

	var upstreamHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(upstream.Close)

	t.Run("antigravity_search_never_retries_direct_with_proxy", func(t *testing.T) {
		ag := providers.KnownProviders["antigravity"]
		origBase := ag.BaseURL
		ag.BaseURL = upstream.URL
		providers.KnownProviders["antigravity"] = ag
		t.Cleanup(func() {
			ag.BaseURL = origBase
			providers.KnownProviders["antigravity"] = ag
		})

		req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"query":"go"}`))
		rec := httptest.NewRecorder()
		conn := &models.ProviderConnection{
			ID:   "conn-ag-proxy",
			Data: `{"projectId":"proj-1"}`,
		}
		connData := &chat.ConnectionData{
			APIKey:           "ag-secret",
			ProxyPoolID:      "pool-1",
			ResolvedProxyURL: "http://127.0.0.1:1",
		}
		upErr := h.tryAntigravitySearchConn(rec, req, []byte(`{}`), "go", 5, "search", conn, connData)
		if upErr == nil {
			t.Fatal("expected transport error for unreachable proxy")
		}
		if got := direct.hits.Load(); got != 0 {
			t.Fatalf("directHTTPClient hit %d time(s) for proxy-assigned antigravity connection", got)
		}
		if got := upstreamHits.Load(); got != 0 {
			t.Fatalf("upstream hit %d time(s) bypassing proxy", got)
		}
	})

	t.Run("xquik_search_never_retries_direct_with_proxy", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/v1/search", strings.NewReader(`{"query":"go"}`))
		rec := httptest.NewRecorder()
		conn := &models.ProviderConnection{
			ID: "conn-xq-proxy",
		}
		connData := &chat.ConnectionData{
			APIKey:           "xq-secret",
			BaseURL:          upstream.URL,
			ProxyPoolID:      "pool-1",
			ResolvedProxyURL: "http://127.0.0.1:1",
		}
		upErr := h.tryXquikSearchConn(rec, req, "go", 5, "Latest", "", "", "xquik", conn, connData)
		if upErr == nil {
			t.Fatal("expected transport error for unreachable proxy")
		}
		if got := direct.hits.Load(); got != 0 {
			t.Fatalf("directHTTPClient hit %d time(s) for proxy-assigned xquik connection", got)
		}
		if got := upstreamHits.Load(); got != 0 {
			t.Fatalf("upstream hit %d time(s) bypassing proxy", got)
		}
	})
}
