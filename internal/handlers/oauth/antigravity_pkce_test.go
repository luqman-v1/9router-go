package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// TestAntigravityPKCE covers the upstream 131e4476b parity slice for the
// Antigravity dashboard sign-in: the authorize URL must carry an S256
// code_challenge, and the exchange must only accept a server-issued,
// unexpired state whose redirect_uri and code_verifier match what was
// issued with that state.
func TestAntigravityPKCE(t *testing.T) {
	var gotVerifier string
	mockGoogle := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotVerifier = r.FormValue("code_verifier")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ya29.pkce_test","refresh_token":"1//pkce_refresh","expires_in":3600,"token_type":"Bearer"}`))
	}))
	defer mockGoogle.Close()
	oldTokenURL := googleOAuthTokenURL
	googleOAuthTokenURL = mockGoogle.URL + "/token"
	defer func() { googleOAuthTokenURL = oldTokenURL }()

	handler := NewOAuthHandler(nil)

	t.Run("authorize URL carries S256 code challenge", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/antigravity/authorize?redirect_uri=http%3A%2F%2Flocalhost%3A20130%2Fcallback", nil)
		rec := httptest.NewRecorder()
		handler.HandleAntigravityAuthorize(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var res struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		u, err := url.Parse(res.URL)
		if err != nil {
			t.Fatalf("parse auth URL: %v", err)
		}
		q := u.Query()
		if q.Get("code_challenge") == "" {
			t.Fatalf("authorize URL carries no code_challenge: %s", res.URL)
		}
		if got := q.Get("code_challenge_method"); got != "S256" {
			t.Errorf("code_challenge_method = %q, want S256", got)
		}
	})

	t.Run("exchange with unknown state is rejected", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/oauth/antigravity/exchange",
			strings.NewReader(`{"code":"c","redirectUri":"http://localhost:20130/callback","state":"never-issued"}`))
		rec := httptest.NewRecorder()
		handler.HandleAntigravityExchange(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 for an exchange whose state was never issued: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("exchange redirect_uri must match the issued state", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/antigravity/authorize?state=pkce-bind-state&redirect_uri=http%3A%2F%2Flocalhost%3A20130%2Fcallback", nil)
		rec := httptest.NewRecorder()
		handler.HandleAntigravityAuthorize(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("authorize status = %d: %s", rec.Code, rec.Body.String())
		}
		req = httptest.NewRequest(http.MethodPost, "/api/oauth/antigravity/exchange",
			strings.NewReader(`{"code":"c","redirectUri":"http://localhost:20131/callback","state":"pkce-bind-state"}`))
		rec = httptest.NewRecorder()
		handler.HandleAntigravityExchange(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400 when redirectUri does not match the issued state: %s", rec.Code, rec.Body.String())
		}
	})

	t.Run("exchange sends the verifier bound to the issued state", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/oauth/antigravity/authorize?state=pkce-verifier-state&redirect_uri=http%3A%2F%2Flocalhost%3A20130%2Fcallback", nil)
		rec := httptest.NewRecorder()
		handler.HandleAntigravityAuthorize(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("authorize status = %d: %s", rec.Code, rec.Body.String())
		}
		var res struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		u, err := url.Parse(res.URL)
		if err != nil {
			t.Fatalf("parse auth URL: %v", err)
		}
		wantChallenge := u.Query().Get("code_challenge")

		gotVerifier = ""
		req = httptest.NewRequest(http.MethodPost, "/api/oauth/antigravity/exchange",
			strings.NewReader(`{"code":"c","redirectUri":"http://localhost:20130/callback","state":"pkce-verifier-state"}`))
		rec = httptest.NewRecorder()
		handler.HandleAntigravityExchange(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("exchange status = %d: %s", rec.Code, rec.Body.String())
		}
		if gotVerifier == "" {
			t.Fatal("the token exchange sent no code_verifier")
		}
		sum := sha256.Sum256([]byte(gotVerifier))
		if challenge := base64.RawURLEncoding.EncodeToString(sum[:]); challenge != wantChallenge {
			t.Fatalf("code_verifier hashes to %q, want the issued code_challenge %q", challenge, wantChallenge)
		}
	})
}
