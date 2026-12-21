package providers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// kimi-coding / qoder / codebuddy / cline style token endpoints rotate the
// refresh grant on every refresh. The legacy providers.RefreshToken path must
// surface the rotated token through ParseRefreshResponse and carry it into
// BuildConnectionUpdate (internal/proxy/oauth already does), and must not send
// an empty client_secret the way the standard refresher omits it
// (internal/proxy/oauth/standard.go guards `if clientSecret != ""`).
func TestRefreshTokenRotatesGrantAndOmitsEmptyClientSecret(t *testing.T) {
	var gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-1","refresh_token":"rt-rotated","expires_in":3600}`))
	}))
	defer server.Close()

	resp, err := RefreshToken(OAuthClientConfig{ClientID: "cid", TokenURL: server.URL}, "rt-orig")
	if err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if !strings.Contains(gotBody, "client_id=cid") || !strings.Contains(gotBody, "refresh_token=rt-orig") {
		t.Fatalf("request body missing standard fields: %s", gotBody)
	}
	if strings.Contains(gotBody, "client_secret") {
		t.Errorf("request body sent client_secret for an empty-secret config: %s", gotBody)
	}
	// Map-level on purpose: compiles on the pristine base, where the rotated
	// grant is dropped (nil) instead of carried — ParseRefreshResponse must
	// surface refresh_token for BuildConnectionUpdate to publish it.
	update := resp.BuildConnectionUpdate()
	if update["refreshToken"] != "rt-rotated" {
		t.Errorf("BuildConnectionUpdate refreshToken = %v, want rt-rotated (update: %v)", update["refreshToken"], update)
	}
}

// A config that does carry a secret keeps sending it.
func TestRefreshTokenKeepsNonEmptyClientSecret(t *testing.T) {
	var gotBody string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"at-1","expires_in":3600}`))
	}))
	defer server.Close()

	if _, err := RefreshToken(OAuthClientConfig{ClientID: "cid", ClientSecret: "cs-real", TokenURL: server.URL}, "rt-orig"); err != nil {
		t.Fatalf("RefreshToken: %v", err)
	}
	if !strings.Contains(gotBody, "client_secret=cs-real") {
		t.Errorf("request body dropped the configured client_secret: %s", gotBody)
	}
}

// A response without refresh_token must not overwrite the stored grant.
func TestBuildConnectionUpdateOmitsEmptyRefreshToken(t *testing.T) {
	update := (&OAuthTokenResponse{AccessToken: "at-2", ExpiresIn: 60}).BuildConnectionUpdate()
	if _, ok := update["refreshToken"]; ok {
		t.Errorf("BuildConnectionUpdate carried refreshToken %v for an empty response field", update["refreshToken"])
	}
	if update["accessToken"] != "at-2" {
		t.Errorf("accessToken = %v, want at-2", update["accessToken"])
	}
}
