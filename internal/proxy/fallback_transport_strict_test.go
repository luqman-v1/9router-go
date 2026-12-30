package proxy

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

// A request marked WithStrictProxy must never be completed from the host's
// real IP. FallbackTransport sits below doRequestOnce's strict gate — inside
// the client's transport chain — so its own direct replay is a path the strict
// decision has to gate too, or a refused proxy silently publishes egress.

func TestFallbackTransport_StrictProxyForbidsDirectFallback(t *testing.T) {
	var directHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		directHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	deadURL, err := url.Parse("http://127.0.0.1:1")
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	client := &http.Client{Transport: &FallbackTransport{
		Base:   &http.Transport{Proxy: http.ProxyURL(deadURL)},
		Direct: &http.Transport{},
	}}

	_, err = DoRequest(WithStrictProxy(context.Background(), true), client, "POST", upstream.URL, nil, []byte(`{"model":"x"}`))
	if err == nil {
		t.Fatal("a strict-proxy request whose proxy fails must error, not fall back direct")
	}
	if !strings.Contains(err.Error(), "refusing to route direct") {
		t.Errorf("the error must name the egress decision, got %v", err)
	}
	if got := directHits.Load(); got != 0 {
		t.Errorf("strict request reached the upstream %d time(s) from the real IP via FallbackTransport's direct replay", got)
	}
}
