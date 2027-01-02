package oauth

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestStartProxyRejectsInvalidAppPort(t *testing.T) {
	h := &OAuthHandler{}
	badPorts := []string{
		"@evil.example",
		"8080/x",
		"0",
		"65536",
		"-1",
		"08080",
		"8080?a=1",
	}

	for _, port := range badPorts {
		t.Run("codex_"+port, func(t *testing.T) {
			q := url.Values{
				"app_port":      {port},
				"state":         {"s1"},
				"code_verifier": {"v1"},
				"redirect_uri":  {codexRedirectURI},
			}
			req := httptest.NewRequest(http.MethodGet, "/api/oauth/codex/start-proxy?"+q.Encode(), nil)
			rec := httptest.NewRecorder()
			h.HandleCodexStartProxy(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("app_port=%q: got status %d, want 400: %s", port, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "invalid app_port") {
				t.Fatalf("app_port=%q: body %q missing invalid app_port", port, rec.Body.String())
			}
		})

		t.Run("chatgpt_"+port, func(t *testing.T) {
			q := url.Values{
				"app_port":      {port},
				"state":         {"s1"},
				"code_verifier": {"v1"},
				"redirect_uri":  {chatgptRedirectURI},
			}
			req := httptest.NewRequest(http.MethodGet, "/api/oauth/chatgpt/start-proxy?"+q.Encode(), nil)
			rec := httptest.NewRecorder()
			h.HandleChatGptStartProxy(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("app_port=%q: got status %d, want 400: %s", port, rec.Code, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "invalid app_port") {
				t.Fatalf("app_port=%q: body %q missing invalid app_port", port, rec.Body.String())
			}
		})
	}
}

func TestRedirectToDashboardValidatesAppPort(t *testing.T) {
	bad := &codexProxy{appPort: "@evil.example"}
	req := httptest.NewRequest(http.MethodGet, "/auth/callback?state=other&code=abc", nil)
	rec := httptest.NewRecorder()
	bad.redirectToDashboard(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("got status %d, want 400 for invalid appPort", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Fatalf("expected empty Location header, got %q", loc)
	}

	good := &codexProxy{appPort: "20130"}
	req = httptest.NewRequest(http.MethodGet, "/auth/callback?state=other&code=abc", nil)
	rec = httptest.NewRecorder()
	good.redirectToDashboard(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("got status %d, want 302 for valid appPort", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "http://localhost:20130/callback?state=other&code=abc" {
		t.Fatalf("Location = %q, want http://localhost:20130/callback?state=other&code=abc", loc)
	}
}
