package dashboard

import (
	"crypto/sha256"
	"encoding/hex"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
	"9router/proxy/internal/handlers/sso"
)

// wantSSOFingerprint mirrors the gate's hash independently: SHA-256 over the
// normalized field values joined by newlines, so the seeded expectation is
// derived here rather than reusing the code under test.
func wantSSOFingerprint(parts ...string) string {
	normalized := make([]string, 0, len(parts))
	for _, part := range parts {
		normalized = append(normalized, strings.TrimSpace(part))
	}
	sum := sha256.Sum256([]byte(strings.Join(normalized, "\n")))
	return hex.EncodeToString(sum[:])
}

// newFakeOIDC serves a discovery document plus a token endpoint that rejects
// the fake code with invalid_grant, which is how the probe reads "the client
// secret was accepted".
func newFakeOIDC(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		origin := "http://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"authorization_endpoint":"` + origin + `/authorize","token_endpoint":"` + origin + `/token","jwks_uri":"` + origin + `/keys"}`))
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"code is invalid"}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

// ssoGateRouter mounts the settings routes plus the OIDC test route the gate
// trusts, so a test can prove the full operator flow: test, then save.
func ssoGateRouter(repo *db.Repo, h *DashboardHandler) chi.Router {
	r := setupTestRouterWith(repo, h)
	r.Post("/api/auth/oidc/test", sso.NewHandler(repo).HandleOidcTest)
	return r
}

func putSettings(t *testing.T, router chi.Router, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/settings", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// The SSO-only gate (9router-pro v0.5.109-pro.16): a settings save that
// reaches a password-less mode must describe a configuration that passed a
// connection test. Before the port, every row below answered 200 and the
// operator could save a configuration that locks them out.
func TestHandleUpdateSettings_SSOOnlyGate(t *testing.T) {
	const (
		issuer      = "https://idp.example.com"
		clientID    = "client-123"
		secretValue = "idp-client-secret-value"
	)

	t.Run("refuses an untested SSO-only switch", func(t *testing.T) {
		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		router := ssoGateRouter(repo, NewDashboardHandler(repo))

		code, body := putSettings(t, router,
			`{"authMode":"oidc","oidcIssuerUrl":"`+issuer+`","oidcClientId":"`+clientID+`","oidcClientSecret":"`+secretValue+`"}`)
		if code != http.StatusBadRequest {
			t.Fatalf("untested SSO-only switch: status = %d, want 400: %s", code, body)
		}
		if !strings.Contains(body, "has not passed a connection test") {
			t.Errorf("expected the untested-config message, got %s", body)
		}
		raw, err := repo.GetSettingsRaw()
		if err != nil {
			t.Fatalf("read settings: %v", err)
		}
		if raw["authMode"] == "oidc" {
			t.Error("a refused save must not write the settings row")
		}
	})

	t.Run("refuses an incomplete SSO-only configuration", func(t *testing.T) {
		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		router := ssoGateRouter(repo, NewDashboardHandler(repo))

		code, body := putSettings(t, router, `{"authMode":"sso","oidcClientId":"`+clientID+`"}`)
		if code != http.StatusBadRequest {
			t.Fatalf("incomplete SSO-only switch: status = %d, want 400: %s", code, body)
		}
		if !strings.Contains(body, "incomplete") || !strings.Contains(body, "oidcIssuerUrl") {
			t.Errorf("expected the missing-fields message, got %s", body)
		}
	})

	t.Run("refuses an IdP-field change while already SSO-only", func(t *testing.T) {
		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		router := ssoGateRouter(repo, NewDashboardHandler(repo))

		// An SSO-only instance whose current configuration passed a test.
		seed := map[string]any{
			"authMode":         "sso",
			"ssoType":          "oidc",
			"oidcIssuerUrl":    issuer,
			"oidcClientId":     clientID,
			"oidcClientSecret": secretValue,
			"ssoLastTestOk": map[string]any{
				"oidc": map[string]any{
					"fingerprint": wantSSOFingerprint("oidc", issuer, clientID, secretValue),
					"testedAt":    "2026-11-02T00:00:00Z",
				},
			},
		}
		if err := repo.UpdateSettingsRaw(seed); err != nil {
			t.Fatalf("seed settings: %v", err)
		}

		// Rotating only the issuer must not pass on the old fingerprint.
		code, body := putSettings(t, router, `{"oidcIssuerUrl":"https://rotated.example.com"}`)
		if code != http.StatusBadRequest {
			t.Fatalf("IdP-field change: status = %d, want 400: %s", code, body)
		}
		raw, err := repo.GetSettingsRaw()
		if err != nil {
			t.Fatalf("read settings: %v", err)
		}
		if raw["oidcIssuerUrl"] != issuer {
			t.Errorf("a refused save must keep the stored issuer, got %v", raw["oidcIssuerUrl"])
		}
	})

	t.Run("allows the switch after a passing test of the same configuration", func(t *testing.T) {
		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		router := ssoGateRouter(repo, NewDashboardHandler(repo))
		idp := newFakeOIDC(t)

		testBody := `{"issuerUrl":"` + idp.URL + `","clientId":"` + clientID + `","clientSecret":"` + secretValue + `"}`
		req := httptest.NewRequest(http.MethodPost, "/api/auth/oidc/test", strings.NewReader(testBody))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("oidc test: status = %d, want 200: %s", rec.Code, rec.Body.String())
		}

		code, body := putSettings(t, router,
			`{"authMode":"oidc","oidcIssuerUrl":"`+idp.URL+`","oidcClientId":"`+clientID+`","oidcClientSecret":"`+secretValue+`"}`)
		if code != http.StatusOK {
			t.Fatalf("tested switch: status = %d, want 200: %s", code, body)
		}
		raw, err := repo.GetSettingsRaw()
		if err != nil {
			t.Fatalf("read settings: %v", err)
		}
		if raw["authMode"] != "oidc" {
			t.Errorf("authMode = %v, want oidc", raw["authMode"])
		}
	})

	t.Run("refuses a client-supplied ssoLastTestOk", func(t *testing.T) {
		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		router := ssoGateRouter(repo, NewDashboardHandler(repo))

		code, body := putSettings(t, router, `{"ssoLastTestOk":{"oidc":{"fingerprint":"forged"}}}`)
		if code != http.StatusBadRequest {
			t.Fatalf("forged test record: status = %d, want 400: %s", code, body)
		}
		if !strings.Contains(body, "read-only") {
			t.Errorf("expected the read-only message, got %s", body)
		}
	})

	t.Run("password-mode saves are never gated", func(t *testing.T) {
		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		router := ssoGateRouter(repo, NewDashboardHandler(repo))

		code, body := putSettings(t, router, `{"authMode":"password","oidcIssuerUrl":"`+issuer+`"}`)
		if code != http.StatusOK {
			t.Fatalf("password-mode save: status = %d, want 200: %s", code, body)
		}
	})

	t.Run("the settings response strips ssoLastTestOk", func(t *testing.T) {
		repo, cleanup := setupSettingsTestDB(t)
		defer cleanup()
		router := ssoGateRouter(repo, NewDashboardHandler(repo))

		if err := repo.UpdateSettingsRaw(map[string]any{
			"ssoLastTestOk": map[string]any{
				"oidc": map[string]any{"fingerprint": "abc", "testedAt": "2026-11-02T00:00:00Z"},
			},
			"requireLogin": true,
		}); err != nil {
			t.Fatalf("seed settings: %v", err)
		}
		req := httptest.NewRequest(http.MethodGet, "/api/settings", nil)
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/settings: status = %d, want 200: %s", rec.Code, rec.Body.String())
		}
		var got map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode response: %v", err)
		}
		if _, leaked := got["ssoLastTestOk"]; leaked {
			t.Error("the settings response must not expose the recorded test pass")
		}
	})
}
