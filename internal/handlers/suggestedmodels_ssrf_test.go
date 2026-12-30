package handlers

import (
	"context"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/proxy"
)

// TestSuggestedModelsRedirectRefusesPrivateTarget covers the authenticated-SSRF
// fix for the suggested-models handler: a caller-supplied feed that 302s to a
// loopback probe must never reach the probe. The feed itself is reachable (the
// request context carries the loopback opt-in, feedHits asserts it), so the
// empty catalogue comes from the redirect refusal, not a dead client.
func TestSuggestedModelsRedirectRefusesPrivateTarget(t *testing.T) {
	var probeHits, feedHits atomic.Int32
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"data":[{"id":"pwned/free","name":"Pwned","context_length":1000,"pricing":{"prompt":"0","completion":"0"}}]}`))
	}))
	defer probe.Close()
	probeURL, err := url.Parse(probe.URL)
	if err != nil {
		t.Fatalf("parse probe URL: %v", err)
	}

	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		feedHits.Add(1)
		http.Redirect(w, r, "http://127.0.0.1:"+probeURL.Port()+"/", http.StatusFound)
	}))
	defer feed.Close()

	req := httptest.NewRequest(http.MethodGet,
		"/api/providers/suggested-models?url="+url.QueryEscape(feed.URL)+"&type=vercel-free", nil).
		WithContext(proxy.WithAllowLoopback(context.Background()))
	rec := httptest.NewRecorder()
	HandleSuggestedModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data []suggestedModel `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}
	if n := feedHits.Load(); n != 1 {
		t.Fatalf("feed saw %d requests, want 1 (the feed hop must work)", n)
	}
	if n := probeHits.Load(); n != 0 {
		t.Fatalf("probe saw %d connections; redirect to loopback must be refused", n)
	}
	if len(out.Data) != 0 {
		t.Fatalf("expected empty catalogue for refused redirect, got %v", out.Data)
	}
}

// TestSuggestedModelsRedirectRefusesMetadata covers the second acceptance
// case: a 302 to the cloud-metadata endpoint is refused before it is dialled.
func TestSuggestedModelsRedirectRefusesMetadata(t *testing.T) {
	var feedHits atomic.Int32
	feed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		feedHits.Add(1)
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer feed.Close()

	req := httptest.NewRequest(http.MethodGet,
		"/api/providers/suggested-models?url="+url.QueryEscape(feed.URL)+"&type=vercel-free", nil).
		WithContext(proxy.WithAllowLoopback(context.Background()))
	rec := httptest.NewRecorder()
	HandleSuggestedModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if n := feedHits.Load(); n != 1 {
		t.Fatalf("feed saw %d requests, want 1", n)
	}
	var out struct {
		Data []suggestedModel `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}
	if len(out.Data) != 0 {
		t.Fatalf("expected empty catalogue for metadata redirect, got %v", out.Data)
	}
}

// TestSuggestedModelsRefusesNonHTTPScheme covers pre-fetch validation: a
// non-http(s) caller URL is refused before any dial.
func TestSuggestedModelsRefusesNonHTTPScheme(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet,
		"/api/providers/suggested-models?url="+url.QueryEscape("file:///etc/passwd")+"&type=vercel-free", nil)
	rec := httptest.NewRecorder()
	HandleSuggestedModels(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Data []suggestedModel `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}
	if len(out.Data) != 0 {
		t.Fatalf("expected empty catalogue for file:// URL, got %v", out.Data)
	}
}

// TestSuggestedModelsURLGuard table-tests the URL classifier: scheme and
// IP-literal host rules. Hostname targets stay allowed here — the strict
// dialer re-judges every resolved address at dial time.
func TestSuggestedModelsURLGuard(t *testing.T) {
	loopbackCtx := proxy.WithAllowLoopback(context.Background())
	cases := []struct {
		name string
		raw  string
		ctx  context.Context
		want bool
	}{
		{"public ip literal", "http://93.184.216.34/v1/models", nil, true},
		{"public https hostname", "https://openrouter.ai/api/v1/models", nil, true},
		{"public resolver", "http://8.8.8.8/", nil, true},
		{"loopback", "http://127.0.0.1:8080/", nil, false},
		{"loopback v6", "http://[::1]:8080/", nil, false},
		{"loopback zoned", "http://[::1%25lo]:8080/", nil, false},
		{"rfc1918 10/8", "http://10.0.0.5/", nil, false},
		{"rfc1918 172.16/12", "http://172.16.0.9/", nil, false},
		{"rfc1918 192.168/16", "http://192.168.1.1/", nil, false},
		{"metadata link-local", "http://169.254.169.254/latest/meta-data/", nil, false},
		{"ula", "http://[fd00::1]/", nil, false},
		{"cgnat alibaba metadata", "http://100.100.100.200/", nil, false},
		{"file scheme", "file:///etc/passwd", nil, false},
		{"ftp scheme", "ftp://example.com/models", nil, false},
		{"empty host", "http:///path", nil, false},
		{"loopback opt-in ctx", "http://127.0.0.1:8080/", loopbackCtx, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			u, err := url.Parse(tc.raw)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.raw, err)
			}
			if got := suggestedModelsURLAllowed(tc.ctx, u); got != tc.want {
				t.Fatalf("suggestedModelsURLAllowed(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		})
	}
}
