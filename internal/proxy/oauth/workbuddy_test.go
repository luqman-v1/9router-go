package oauth

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/providers"
)

// WorkBuddy refresh against a fake gateway (upstream decolua/9router
// 91c02d64, refreshWorkbuddyToken): the refresh token rides the
// X-Refresh-Token header and the envelope is the gateway's own {code,data}
// shape.
func TestRefreshWorkBuddyToken(t *testing.T) {
	oldURL := workbuddyRefreshURL
	defer func() { workbuddyRefreshURL = oldURL }()

	var gotRefreshHeader, gotContentType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRefreshHeader = r.Header.Get("X-Refresh-Token")
		gotContentType = r.Header.Get("Content-Type")
		if r.Header.Get("X-IDE-Type") != "WorkBuddy" {
			t.Errorf("X-IDE-Type = %q, want WorkBuddy", r.Header.Get("X-IDE-Type"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"accessToken":"at-2","expiresIn":7200}}`))
	}))
	defer srv.Close()
	workbuddyRefreshURL = srv.URL

	result, err := refreshWorkBuddy(t.Context(), &Params{RefreshToken: "rt-1"})
	if err != nil {
		t.Fatalf("refreshWorkBuddy: %v", err)
	}
	if result.AccessToken != "at-2" || result.ExpiresIn != 7200 {
		t.Errorf("result = %+v", result)
	}
	// The gateway may omit the rotated refresh token; the stored one stays.
	if result.RefreshToken != "rt-1" {
		t.Errorf("refreshToken = %q, want the stored rt-1", result.RefreshToken)
	}
	if gotRefreshHeader != "rt-1" {
		t.Errorf("X-Refresh-Token = %q, want rt-1", gotRefreshHeader)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
}

// A non-zero code or a missing token is a hard failure the tick reads as a
// status, not a silent no-op.
func TestRefreshWorkBuddyToken_failures(t *testing.T) {
	oldURL := workbuddyRefreshURL
	defer func() { workbuddyRefreshURL = oldURL }()

	for _, tt := range []struct {
		name string
		body string
	}{
		{"non-zero code", `{"code":11217,"msg":"pending"}`},
		{"no token", `{"code":0,"data":{}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.body))
			}))
			defer srv.Close()
			workbuddyRefreshURL = srv.URL

			_, err := refreshWorkBuddy(t.Context(), &Params{RefreshToken: "rt-1"})
			if err == nil {
				t.Fatal("expected a failure")
			}
			var refreshErr *providers.OAuthRefreshError
			if !errors.As(err, &refreshErr) {
				t.Fatalf("error = %v, want an OAuthRefreshError", err)
			}
		})
	}
}
