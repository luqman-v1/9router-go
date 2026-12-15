package sso

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// wantFingerprint mirrors the gate's hash independently: SHA-256 over the
// normalized field values joined by newlines, so the test proves the
// recorded value rather than re-deriving it from the code under test.
func wantFingerprint(parts ...string) string {
	normalized := make([]string, 0, len(parts))
	for _, part := range parts {
		normalized = append(normalized, strings.TrimSpace(part))
	}
	sum := sha256.Sum256([]byte(strings.Join(normalized, "\n")))
	return hex.EncodeToString(sum[:])
}

// newFakeOIDCProvider serves a discovery document and a token endpoint that
// rejects the fake authorization code with invalid_grant, which is how the
// probe reads "the client secret was accepted".
func newFakeOIDCProvider(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		origin := "http://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"issuer":"fake","authorization_endpoint":"` + origin + `/authorize","token_endpoint":"` + origin + `/token","jwks_uri":"` + origin + `/keys"}`))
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

// A passing OIDC test must record the tested configuration's fingerprint in
// settings, because the SSO-only gate on the settings write trusts nothing
// else. Port of 9router-pro v0.5.109-pro.16 (opt44/opt46).
func TestHandleOidcTest_RecordsSSOTestOK(t *testing.T) {
	repo, cleanup := newTestRepo(t)
	defer cleanup()
	idp := newFakeOIDCProvider(t)
	router := newTestRouter(repo)

	const (
		clientID     = "client-123"
		clientSecret = "idp-client-secret-value"
	)
	body := fmt.Sprintf(`{"issuerUrl":%q,"clientId":%q,"clientSecret":%q}`, idp.URL, clientID, clientSecret)
	req := httptest.NewRequest(http.MethodPost, "/api/auth/oidc/test", strings.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("test status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	raw, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	last, _ := raw["ssoLastTestOk"].(map[string]any)
	oidc, _ := last["oidc"].(map[string]any)
	got, _ := oidc["fingerprint"].(string)
	want := wantFingerprint("oidc", idp.URL, clientID, clientSecret)
	if got != want {
		t.Fatalf("recorded oidc fingerprint = %q, want %q", got, want)
	}
	if testedAt, _ := oidc["testedAt"].(string); strings.TrimSpace(testedAt) == "" {
		t.Error("recorded pass carries no testedAt timestamp")
	}
}

// A failed secret check answers ok:false and must record nothing: a test the
// IdP rejected can never arm the gate.
func TestHandleOidcTest_RejectedSecretRecordsNothing(t *testing.T) {
	repo, cleanup := newTestRepo(t)
	defer cleanup()
	idp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, ".well-known") {
			origin := "http://" + r.Host
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"token_endpoint":"` + origin + `/token"}`))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid_client"}`))
	}))
	t.Cleanup(idp.Close)
	router := newTestRouter(repo)

	body := `{"issuerUrl":"` + idp.URL + `","clientId":"client-123","clientSecret":"wrong-secret"}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/oidc/test", strings.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("test status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"ok":false`) {
		t.Fatalf("expected ok:false for a rejected secret, got %s", rec.Body.String())
	}

	raw, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	if _, recorded := raw["ssoLastTestOk"]; recorded {
		t.Error("a rejected client secret must not record a test pass")
	}
}

// A passing SAML test records the SAML fingerprint, issuer default included,
// so the gate hashes the same bytes the test proved.
func TestHandleSamlTest_RecordsSSOTestOK(t *testing.T) {
	repo, cleanup := newTestRepo(t)
	defer cleanup()
	router := newTestRouter(repo)

	cert := selfSignedPEM(t)
	entryPoint := "https://idp.example.com/saml/sso"
	body := `{"samlEntryPoint":"` + entryPoint + `","samlCert":` + toJSONString(cert) + `}`
	req := httptest.NewRequest(http.MethodPost, "/api/auth/saml/test", strings.NewReader(body))
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("test status = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	raw, err := repo.GetSettingsRaw()
	if err != nil {
		t.Fatalf("read settings: %v", err)
	}
	last, _ := raw["ssoLastTestOk"].(map[string]any)
	saml, _ := last["saml"].(map[string]any)
	got, _ := saml["fingerprint"].(string)
	want := wantFingerprint("saml", entryPoint, "urn:9router:sp", cert)
	if got != want {
		t.Fatalf("recorded saml fingerprint = %q, want %q", got, want)
	}
}
