package oauth

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/providers"
)

// withOpencodeConsoleTokenServer points the refresher at an httptest server
// and restores the vendor endpoint afterwards.
func withOpencodeConsoleTokenServer(t *testing.T, h http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(h)
	orig := opencodeConsoleTokenURL
	opencodeConsoleTokenURL = srv.URL
	t.Cleanup(func() {
		opencodeConsoleTokenURL = orig
		srv.Close()
	})
	return srv
}

func TestOpencodeConsoleRefreshRegisteredForBothLanes(t *testing.T) {
	for _, provider := range []string{"opencode-go", "opencode-zen"} {
		if Get(provider) == nil {
			t.Errorf("Get(%q) = nil, want the Console refresher (one Console grant serves both lanes)", provider)
		}
	}
}

func TestRefreshOpencodeConsole_success(t *testing.T) {
	var gotBody, gotUA, gotContentType string
	withOpencodeConsoleTokenServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		gotBody, gotUA, gotContentType = string(body), r.Header.Get("User-Agent"), r.Header.Get("Content-Type")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"oc-access-2","refresh_token":"oc-refresh-2","expires_in":7200,"org_id":"org-7"}`))
	})

	result, err := refreshOpencodeConsole(t.Context(), &Params{
		Provider: "opencode-go", RefreshToken: "rt-1", Client: &http.Client{},
	})
	if err != nil {
		t.Fatalf("refreshOpencodeConsole: %v", err)
	}
	// The request is JSON, not form-encoded, and carries the CLI agent.
	if !strings.Contains(gotBody, `"grant_type":"refresh_token"`) {
		t.Errorf("request body missing grant_type: %s", gotBody)
	}
	if !strings.Contains(gotBody, `"refresh_token":"rt-1"`) {
		t.Errorf("request body missing refresh_token: %s", gotBody)
	}
	if !strings.Contains(gotBody, `"client_id":"opencode-cli"`) {
		t.Errorf("request body missing client_id: %s", gotBody)
	}
	if gotContentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", gotContentType)
	}
	if gotUA != "opencode/1.18.31" {
		t.Errorf("User-Agent = %q, want the OpenCode CLI agent", gotUA)
	}
	if result.AccessToken != "oc-access-2" {
		t.Errorf("AccessToken = %q, want oc-access-2", result.AccessToken)
	}
	if result.RefreshToken != "oc-refresh-2" {
		t.Errorf("RefreshToken = %q, want the rotated oc-refresh-2", result.RefreshToken)
	}
	if result.ExpiresIn != 7200 {
		t.Errorf("ExpiresIn = %d, want 7200", result.ExpiresIn)
	}
	if result.ProviderSpecificData["orgId"] != "org-7" {
		t.Errorf("orgId = %v, want org-7", result.ProviderSpecificData["orgId"])
	}
}

// The Console may omit the rotated refresh token; the stored one is kept so
// the next refresh does not spend a token the answer dropped.
func TestRefreshOpencodeConsole_keepsOldRefreshToken(t *testing.T) {
	withOpencodeConsoleTokenServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"oc-access-3"}`))
	})
	result, err := refreshOpencodeConsole(t.Context(), &Params{Provider: "opencode-zen", RefreshToken: "rt-2"})
	if err != nil {
		t.Fatalf("refreshOpencodeConsole: %v", err)
	}
	if result.RefreshToken != "rt-2" {
		t.Errorf("RefreshToken = %q, want the stored rt-2", result.RefreshToken)
	}
	if result.ExpiresIn != opencodeConsoleDefaultExpiresIn {
		t.Errorf("ExpiresIn = %d, want the %ds default so the row is not refreshed on every tick",
			result.ExpiresIn, opencodeConsoleDefaultExpiresIn)
	}
}

func TestRefreshOpencodeConsole_invalidGrantIsGrantDead(t *testing.T) {
	withOpencodeConsoleTokenServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"refresh token rejected"}`))
	})
	_, err := refreshOpencodeConsole(t.Context(), &Params{Provider: "opencode-go", RefreshToken: "rt-3"})
	if err == nil {
		t.Fatal("expected an error on 400 invalid_grant")
	}
	var refreshErr *providers.OAuthRefreshError
	if !errors.As(err, &refreshErr) || refreshErr.Status != http.StatusBadRequest {
		t.Fatalf("err = %v, want an OAuthRefreshError with status 400", err)
	}
	// The shared classifier stops the request path and the background tick
	// from re-spending a grant only a re-login can revive (upstream drops
	// the credential here).
	if !providers.IsRefreshGrantDead(err) {
		t.Error("IsRefreshGrantDead = false, want true for the rejected Console grant")
	}
}

// A 5xx or a transport failure is not proof the sign-in is gone, so it must
// not read as grant-dead.
func TestRefreshOpencodeConsole_transientFailuresStayAlive(t *testing.T) {
	t.Run("server error", func(t *testing.T) {
		withOpencodeConsoleTokenServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"temporary"}`))
		})
		_, err := refreshOpencodeConsole(t.Context(), &Params{Provider: "opencode-go", RefreshToken: "rt-4"})
		if err == nil {
			t.Fatal("expected an error on HTTP 500")
		}
		if providers.IsRefreshGrantDead(err) {
			t.Error("a 500 must not read as grant-dead")
		}
	})
	t.Run("no access token", func(t *testing.T) {
		withOpencodeConsoleTokenServer(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"expires_in":3600}`))
		})
		if _, err := refreshOpencodeConsole(t.Context(), &Params{Provider: "opencode-go", RefreshToken: "rt-5"}); err == nil {
			t.Fatal("expected an error when the answer carries no access token")
		}
	})
}

// An error field on a 200 body is still a rejection (upstream checks
// data?.error after response.ok).
func TestRefreshOpencodeConsole_errorFieldOnOK(t *testing.T) {
	withOpencodeConsoleTokenServer(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
	})
	_, err := refreshOpencodeConsole(t.Context(), &Params{Provider: "opencode-zen", RefreshToken: "rt-6"})
	if err == nil {
		t.Fatal("expected an error when the body names the rejected grant")
	}
	if !providers.IsRefreshGrantDead(err) {
		t.Error("a 200 body naming invalid_grant must read as grant-dead")
	}
}

func TestRefreshOpencodeConsole_requiresRefreshToken(t *testing.T) {
	withOpencodeConsoleTokenServer(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the token endpoint must not be called without a refresh token")
	})
	if _, err := refreshOpencodeConsole(t.Context(), &Params{Provider: "opencode-go"}); err == nil {
		t.Fatal("expected an error with no refresh token")
	}
}
