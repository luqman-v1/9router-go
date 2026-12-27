package oauth

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/outboundproxy"
)

// newTokenProxyStub relays absolute-URI requests to a fake Google token
// endpoint and counts the relays, so a test can see whether the oauth token
// exchange client dialed through the configured outbound proxy.
func newTokenProxyStub(t *testing.T) (proxyURL string, targetURL string, relays *atomic.Int32) {
	t.Helper()
	var relaysCount atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-1","refresh_token":"rt-1","expires_in":3600,"token_type":"Bearer"}`))
	}))
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Host == "" {
			w.WriteHeader(http.StatusTeapot)
			return
		}
		relaysCount.Add(1)
		resp, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		body := make([]byte, 256)
		n, _ := resp.Body.Read(body)
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body[:n])
	}))
	t.Cleanup(target.Close)
	t.Cleanup(stub.Close)
	return stub.URL, target.URL, &relaysCount
}

// TestOutboundProxyGoogleTokenExchange pins #3120 on the antigravity token
// exchange: with the global outbound proxy configured, the exchange client
// dials through it; with it disabled, the exchange is direct.
func TestOutboundProxyGoogleTokenExchange(t *testing.T) {
	oldTokenURL := googleOAuthTokenURL
	defer func() { googleOAuthTokenURL = oldTokenURL }()

	apply := func(enabled bool, proxyURL string) {
		settings := map[string]any{"outboundProxyEnabled": enabled}
		if proxyURL != "" {
			settings["outboundProxyUrl"] = proxyURL
		}
		outboundproxy.Apply(settings)
	}
	t.Cleanup(func() { apply(false, "") })

	// Enabled: the token exchange goes through the stub.
	proxyURL, targetURL, relays := newTokenProxyStub(t)
	apply(true, proxyURL)
	googleOAuthTokenURL = targetURL + "/token"

	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/api/oauth/antigravity/callback?code=c1", nil)
	data, ok := requestGoogleTokens(w, r, "c1", "http://localhost:8080/callback", "verifier-1", "antigravity")
	if !ok || data == nil || data.AccessToken != "at-1" {
		t.Fatalf("token exchange through the outbound proxy failed: ok=%v data=%+v body=%s", ok, data, w.Body.String())
	}
	if got := relays.Load(); got != 1 {
		t.Fatalf("configured outbound proxy relayed the token exchange %d time(s); want 1", got)
	}

	// Disabled: the same exchange is direct (the stub must not be touched).
	apply(false, "")
	relays.Store(0)
	w = httptest.NewRecorder()
	r = httptest.NewRequest(http.MethodPost, "/api/oauth/antigravity/callback?code=c2", nil)
	if _, ok := requestGoogleTokens(w, r, "c2", "http://localhost:8080/callback", "verifier-2", "antigravity"); !ok {
		t.Fatalf("direct token exchange failed: %s", w.Body.String())
	}
	if got := relays.Load(); got != 0 {
		t.Fatalf("disabled outbound proxy relayed the token exchange %d time(s); want direct", got)
	}
}
