package oauth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestHandlePKCEExchange_TokenErrorSurfacing: a failed code swap must answer
// an actionable message, never the raw body of whatever answered (#2313 —
// a Docker host whose egress proxy 502s Anthropic saw a Cloudflare error
// page pasted into the dashboard).
func TestHandlePKCEExchange_TokenErrorSurfacing(t *testing.T) {
	proxyPage := "<!DOCTYPE html> <!--[if lt IE 7]> <html class=\"no-js ie6 oldie\" lang=\"en-US\"> <![endif]--> " +
		"<head><title>pestit.eu | 502: Bad gateway</title></head><body><div id=\"cf-wrapper\">" +
		"<h1><span>Bad gateway</span> <span class=\"code-label\">Error code 502</span></h1>" +
		strings.Repeat("<div>cloudflare error details padding</div>", 200) +
		"</div></body></html>"

	cases := []struct {
		name       string
		status     int
		body       string
		wantSubstr string
		notSubstr  string
	}{
		{
			name:       "proxy HTML page names the middlebox, not its body",
			status:     http.StatusBadGateway,
			body:       proxyPage,
			wantSubstr: "non-JSON body from 127.0.0.1:",
			notSubstr:  "<html",
		},
		{
			name:       "provider JSON error keeps its description",
			status:     http.StatusBadRequest,
			body:       `{"error":"invalid_grant","error_description":"Authorization code has expired"}`,
			wantSubstr: "Authorization code has expired (invalid_grant",
		},
		{
			name:       "bare provider error string survives",
			status:     http.StatusBadRequest,
			body:       `{"error":"invalid_client"}`,
			wantSubstr: "invalid_client",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer mock.Close()

			old := pkceProviders["claude"]
			pkceProviders["claude"] = &pkceConfig{providers: []string{"claude"}, clientID: "cid", tokenURL: mock.URL, scope: "s", exchangeJSON: true, includeState: true, connPrefix: "claude-", display: "Claude"}
			t.Cleanup(func() { pkceProviders["claude"] = old })

			handler := NewOAuthHandler(nil)
			req := httptest.NewRequest("POST", "/api/oauth/pkce/exchange", strings.NewReader(`{"provider":"claude","code":"c","codeVerifier":"v","state":"s"}`))
			rec := httptest.NewRecorder()
			handler.HandlePKCEExchange(rec, req)
			if rec.Code != http.StatusBadGateway {
				t.Fatalf("expected 502, got %d: %s", rec.Code, rec.Body.String())
			}
			body := rec.Body.String()
			if !strings.Contains(body, tc.wantSubstr) {
				t.Errorf("body missing %q: %s", tc.wantSubstr, body)
			}
			if tc.notSubstr != "" && strings.Contains(body, tc.notSubstr) {
				t.Errorf("body leaked the raw page (%q): %d bytes", tc.notSubstr, len(body))
			}
			if len(body) > 1200 {
				t.Errorf("error body is %d bytes, want a bounded message", len(body))
			}
		})
	}
}

// TestRequestToken_TransportErrorNamesEndpoint: a dial failure names the token
// endpoint, so an unreachable provider is distinguishable from a rejected code.
func TestRequestToken_TransportErrorNamesEndpoint(t *testing.T) {
	old := pkceProviders["claude"]
	pkceProviders["claude"] = &pkceConfig{providers: []string{"claude"}, clientID: "cid", tokenURL: "http://127.0.0.1:1/v1/oauth/token", scope: "s", exchangeJSON: true, includeState: true, connPrefix: "claude-", display: "Claude"}
	t.Cleanup(func() { pkceProviders["claude"] = old })

	ex := &pkceExchange{cfg: pkceProviders["claude"], provider: "claude", code: "c", codeVerifier: "v", state: "s", tokenURL: "http://127.0.0.1:1/v1/oauth/token"}
	_, fail := ex.requestToken(context.Background())
	if fail == nil {
		t.Fatal("expected a failure")
	}
	if !strings.Contains(fail.message, "127.0.0.1:1") {
		t.Errorf("message does not name the endpoint: %q", fail.message)
	}
	if fail.status != http.StatusBadGateway {
		t.Errorf("status = %d, want 502", fail.status)
	}
}
