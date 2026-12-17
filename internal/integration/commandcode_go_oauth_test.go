//go:build integration

package integration

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestCommandCodeGoOAuthLifecycle drives the new provider's OAuth endpoints
// through the production router: authorize returns the studio sign-in URL,
// exchange rejects a mismatched state and an authorization link pasted by
// mistake, and a valid callback stores an oauth connection the dashboard lists
// without exposing the issued API key. A route typo or a handler that only a
// hand-built router reaches fails here.
func TestCommandCodeGoOAuthLifecycle(t *testing.T) {
	env := newEnv(t)

	t.Run("authorize returns the studio URL with the CSRF state", func(t *testing.T) {
		res := env.Get(t, "/api/oauth/commandcode-go/authorize?state=st_it")
		if res.Status != http.StatusOK {
			t.Fatalf("GET authorize = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
		}
		var out struct {
			URL         string `json:"url"`
			AuthURL     string `json:"authUrl"`
			State       string `json:"state"`
			RedirectURI string `json:"redirectUri"`
			Provider    string `json:"provider"`
		}
		res.Decode(t, &out)
		if out.State != "st_it" {
			t.Errorf("state = %q, want the supplied state", out.State)
		}
		if out.Provider != "commandcode-go" {
			t.Errorf("provider = %q, want commandcode-go", out.Provider)
		}
		if out.URL != out.AuthURL {
			t.Errorf("url %q != authUrl %q", out.URL, out.AuthURL)
		}
		if !strings.HasPrefix(out.URL, "https://commandcode.ai/studio/auth/cli?") {
			t.Fatalf("auth url = %q, want the commandcode studio CLI auth page", out.URL)
		}
		u, err := url.Parse(out.URL)
		if err != nil {
			t.Fatalf("parse auth url: %v", err)
		}
		q := u.Query()
		if q.Get("state") != "st_it" || q.Get("mode") != "redirect" {
			t.Errorf("auth query = %v, want state=st_it and mode=redirect", q)
		}
		if !strings.HasSuffix(q.Get("callback"), "/callback") {
			t.Errorf("callback = %q, want the dashboard callback URL", q.Get("callback"))
		}
	})

	t.Run("exchange rejects a mismatched state without writing a connection", func(t *testing.T) {
		res := env.Post(t, "/api/oauth/commandcode-go/exchange", map[string]any{
			"code":  "http://localhost:20130/callback?apiKey=user_it_key&state=st_it&userName=Ada",
			"state": "st_other",
		})
		if res.Status != http.StatusBadRequest {
			t.Fatalf("POST exchange = %d, want 400 (body: %s)", res.Status, truncate(res.Body))
		}
		if !strings.Contains(string(res.Body), "state mismatch") {
			t.Errorf("body %q does not report a state mismatch", truncate(res.Body))
		}
		if len(listConnections(t, env)) != 0 {
			t.Errorf("a rejected exchange wrote a connection")
		}
	})

	t.Run("exchange rejects the authorization link pasted as the callback", func(t *testing.T) {
		res := env.Post(t, "/api/oauth/commandcode-go/exchange", map[string]any{
			"code": "https://commandcode.ai/studio/auth/cli?callback=http%3A%2F%2Flocalhost%3A20130%2Fcallback&state=st_it&mode=redirect",
		})
		if res.Status != http.StatusBadRequest {
			t.Fatalf("POST exchange = %d, want 400 (body: %s)", res.Status, truncate(res.Body))
		}
		if !strings.Contains(string(res.Body), "authorization link") {
			t.Errorf("body %q does not name the authorization-link mistake", truncate(res.Body))
		}
	})

	t.Run("a valid callback stores the connection", func(t *testing.T) {
		res := env.Post(t, "/api/oauth/commandcode-go/exchange", map[string]any{
			"code":  "apiKey=user_it_key&state=st_it&userId=u1&userName=Ada&keyName=laptop",
			"state": "st_it",
		})
		if res.Status != http.StatusOK {
			t.Fatalf("POST exchange = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
		}
		var out struct {
			Status       string `json:"status"`
			ConnectionID string `json:"connectionId"`
			Provider     string `json:"provider"`
			Name         string `json:"name"`
		}
		res.Decode(t, &out)
		if out.Status != "authorized" || out.Provider != "commandcode-go" || out.ConnectionID == "" {
			t.Fatalf("exchange response = %s, want an authorized commandcode-go connection", truncate(res.Body))
		}
		row := requireConnection(t, listConnections(t, env), out.ConnectionID)
		if row.Provider != "commandcode-go" || row.AuthType != "oauth" || row.Name != "Ada" {
			t.Errorf("listed connection = %+v, want provider commandcode-go, authType oauth, name Ada", row)
		}
		if list := env.Get(t, "/api/connections"); strings.Contains(string(list.Body), "user_it_key") {
			t.Errorf("GET /api/connections leaked the issued API key: %s", truncate(list.Body))
		}
	})
}
