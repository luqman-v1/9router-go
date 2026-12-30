package oauth

import (
	"9router/proxy/internal/providers"
	"9router/proxy/internal/updater"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRefreshCline(t *testing.T) {
	var capturedUA, capturedClientType string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("expected POST, got %s", r.Method)
		}
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("expected Content-Type: application/json")
		}
		capturedUA = r.Header.Get("User-Agent")
		capturedClientType = r.Header.Get("X-CLIENT-TYPE")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{
			"success": true,
			"data": {
				"accessToken": "new-cline-access-token",
				"refreshToken": "new-cline-refresh-token",
				"expiresIn": 7200
			}
		}`))
	}))
	defer ts.Close()

	providers.KnownOAuthConfigs["cline"] = providers.OAuthClientConfig{
		TokenURL: ts.URL,
	}
	providers.KnownOAuthConfigs["clinepass"] = providers.OAuthClientConfig{
		TokenURL: ts.URL,
	}

	// Test cline
	p := &Params{
		Client:       ts.Client(),
		Provider:     "cline",
		RefreshToken: "old-refresh-token",
	}

	res, err := RefreshCline(context.Background(), p)
	if err != nil {
		t.Fatalf("expected success, got: %v", err)
	}
	if res.AccessToken != "new-cline-access-token" {
		t.Errorf("expected accessToken 'new-cline-access-token', got: %s", res.AccessToken)
	}
	if res.RefreshToken != "new-cline-refresh-token" {
		t.Errorf("expected refreshToken 'new-cline-refresh-token', got: %s", res.RefreshToken)
	}
	if res.ExpiresIn != 7200 {
		t.Errorf("expected expiresIn 7200, got: %d", res.ExpiresIn)
	}
	if capturedUA != "9Router/"+updater.CurrentVersion {
		t.Errorf("expected User-Agent '9Router/%s', got: %s", updater.CurrentVersion, capturedUA)
	}
	if capturedClientType != "9router" {
		t.Errorf("expected X-CLIENT-TYPE '9router', got: %s", capturedClientType)
	}

	// Verify clinepass is registered in oauth registry
	refresher := Get("clinepass")
	if refresher == nil {
		t.Fatalf("expected clinepass to be registered in oauth registry")
	}

	pPass := &Params{
		Client:       ts.Client(),
		Provider:     "clinepass",
		RefreshToken: "old-refresh-token",
	}
	resPass, err := refresher(context.Background(), pPass)
	if err != nil {
		t.Fatalf("expected clinepass refresh success, got: %v", err)
	}
	if resPass.AccessToken != "new-cline-access-token" {
		t.Errorf("expected accessToken 'new-cline-access-token', got: %s", resPass.AccessToken)
	}
	if resPass.RefreshToken != "new-cline-refresh-token" {
		t.Errorf("expected refreshToken 'new-cline-refresh-token', got: %s", resPass.RefreshToken)
	}
}

func TestRefreshCline_ErrorHandling(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{
			"success": false,
			"error": "failed to refresh token: invalid_grant",
			"data": ""
		}`))
	}))
	defer ts.Close()

	p := &Params{
		Client:       ts.Client(),
		Provider:     "clinepass",
		RefreshToken: "bad-token",
	}
	providers.KnownOAuthConfigs["clinepass"] = providers.OAuthClientConfig{
		TokenURL: ts.URL,
	}

	_, err := RefreshCline(context.Background(), p)
	if err == nil {
		t.Fatalf("expected error from failed refresh, got nil")
	}
}

type clineRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn clineRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

type strictReadCloser struct {
	r      io.Reader
	closed bool
}

func (s *strictReadCloser) Read(p []byte) (int, error) {
	if s.closed {
		return 0, errors.New("http: read on closed response body")
	}
	return s.r.Read(p)
}

func (s *strictReadCloser) Close() error {
	s.closed = true
	return nil
}

func setTempClineConfig(t *testing.T, prov, tokenURL string) {
	t.Helper()
	prev, had := providers.KnownOAuthConfigs[prov]
	providers.KnownOAuthConfigs[prov] = providers.OAuthClientConfig{TokenURL: tokenURL}
	t.Cleanup(func() {
		if had {
			providers.KnownOAuthConfigs[prov] = prev
			return
		}
		delete(providers.KnownOAuthConfigs, prov)
	})
}

func TestRefreshCline_Preserves403WhenDirectFallbackFails(t *testing.T) {
	directFailSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		http.Error(w, "unexpected", http.StatusBadGateway)
	}))
	defer directFailSrv.Close()
	setTempClineConfig(t, "cline", directFailSrv.URL)

	body := &strictReadCloser{r: strings.NewReader(`{"error":"token_revoked"}`)}
	p := &Params{
		Client: &http.Client{
			Transport: clineRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Body:       body,
					Header:     make(http.Header),
					Request:    r,
				}, nil
			}),
		},
		Provider:     "cline",
		RefreshToken: "old-refresh-token",
	}

	_, err := RefreshCline(context.Background(), p)
	if err == nil {
		t.Fatal("expected error from 403 refresh response, got nil")
	}
	var refreshErr *providers.OAuthRefreshError
	if !errors.As(err, &refreshErr) {
		t.Fatalf("expected *providers.OAuthRefreshError, got %T: %v", err, err)
	}
	if refreshErr.Status != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", refreshErr.Status, http.StatusForbidden)
	}
	if !strings.Contains(refreshErr.Body, "token_revoked") {
		t.Fatalf("body = %q, want error payload preserved", refreshErr.Body)
	}
	if !body.closed {
		t.Fatal("expected 403 response body to be closed")
	}
}

func TestRefreshCline_FallsBackToExpiresInWhenExpiresAtInvalidOrPast(t *testing.T) {
	tests := []struct {
		name string
		body string
		want int
	}{
		{
			name: "invalid expiresAt falls back to data.expiresIn",
			body: `{"success":true,"data":{"accessToken":"at-1","refreshToken":"rt-1","expiresAt":"not-rfc3339","expiresIn":7200}}`,
			want: 7200,
		},
		{
			name: "past expiresAt falls back to top-level expiresIn",
			body: `{"success":true,"accessToken":"at-2","refreshToken":"rt-2","expiresAt":"2020-01-01T00:00:00Z","expiresIn":5400}`,
			want: 5400,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer ts.Close()
			setTempClineConfig(t, "cline", ts.URL)

			res, err := RefreshCline(context.Background(), &Params{
				Client:       ts.Client(),
				Provider:     "cline",
				RefreshToken: "old-rt",
			})
			if err != nil {
				t.Fatalf("RefreshCline unexpected error: %v", err)
			}
			if res.ExpiresIn != tc.want {
				t.Fatalf("ExpiresIn = %d, want %d", res.ExpiresIn, tc.want)
			}
		})
	}
}
