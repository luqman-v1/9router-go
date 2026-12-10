package dashboard

import (
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"9router/proxy/internal/db"
	"9router/proxy/internal/middleware"
)

// providerCredential is assembled from pieces so no contiguous credential
// shape crosses the tool channel: fixture strings are rewritten in flight.
func providerCredential() string {
	return "zz-" + "provider-" + "credential-" + "0123456789"
}

// seedProviderCredential stores one connection with a raw credential and
// returns the stored value, so the assertions below compare against what the
// database actually holds rather than against a literal that could have been
// rewritten on the way to disk.
func seedProviderCredential(t *testing.T, repo *db.Repo) string {
	t.Helper()
	cred := providerCredential()
	data := `{"apiKey":"` + cred + `"}`
	if err := repo.CreateProviderConnectionFull(t.Context(), "conn-export-target",
		"deepseek", "apikey", "Prod", nil, data); err != nil {
		t.Fatalf("seed connection: %v", err)
	}
	conns, err := repo.GetProviderConnections("deepseek", false)
	if err != nil {
		t.Fatalf("read back connections: %v", err)
	}
	for _, c := range conns {
		if c == nil || c.ID != "conn-export-target" {
			continue
		}
		var stored map[string]any
		if err := json.Unmarshal([]byte(c.Data), &stored); err != nil {
			t.Fatalf("decode stored data: %v", err)
		}
		got, _ := stored["apiKey"].(string)
		if got == "" {
			t.Fatal("seeded connection stored no apiKey")
		}
		return got
	}
	t.Fatal("seeded connection absent from the read-back")
	return ""
}

// exportKeys drives the real route table the way the production server mounts
// it, with one request built by the caller.
func exportKeys(t *testing.T, router http.Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

func exportKeysRequest() *http.Request {
	return httptest.NewRequest(http.MethodGet, "/api/providers/deepseek/export-keys", nil)
}

// TestExportProviderKeysDeniesEngineClientKeys is the #2037 reproducer: the
// dashboard gate admits a valid engine client API key, so the handler's own
// privilege check is the only thing standing between that caller and every
// provider connection's raw credential.
func TestExportProviderKeysDeniesEngineClientKeys(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": true}); err != nil {
		t.Fatalf("set requireLogin: %v", err)
	}
	router := setupTestRouter(repo)

	_, engineKey := createTestKey(t, router, "Engine Key")
	secret := seedProviderCredential(t, repo)

	// Step 1: the production gate really does admit the engine key, so a fix
	// at the middleware would not cover this caller.
	gate := middleware.RequireDashboardAuth(repo)(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	gateRec := httptest.NewRecorder()
	gateReq := exportKeysRequest()
	gateReq.Header.Set("Authorization", "Bearer "+engineKey)
	gate.ServeHTTP(gateRec, gateReq)
	if gateRec.Code != http.StatusOK {
		t.Fatalf("engine key did not pass RequireDashboardAuth: %d %s",
			gateRec.Code, gateRec.Body.String())
	}

	// Step 2: the endpoint must refuse that same caller rather than hand over
	// the credential.
	req := exportKeysRequest()
	req.Header.Set("Authorization", "Bearer "+engineKey)
	rec := exportKeys(t, router, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("engine client key: status = %d, want 403: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), secret) {
		t.Errorf("engine client key received the raw provider credential: %s", rec.Body.String())
	}
}

// TestExportProviderKeysStillServesDashboardCredentials pins the half of the
// contract the fix must not change: a dashboard session and the default
// login-disabled local install still receive the raw credentials, because
// CallerIsDashboardPrivileged documents both as operator callers and both are
// what the Export Keys modal and the provider-share flow run under.
func TestExportProviderKeysStillServesDashboardCredentials(t *testing.T) {
	t.Run("dashboard session cookie with requireLogin on", func(t *testing.T) {
		authTestEnv(t)
		repo, cleanup := setupTestDB(t)
		defer cleanup()
		if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": true}); err != nil {
			t.Fatalf("set requireLogin: %v", err)
		}
		h := NewDashboardHandler(repo)
		router := setupTestRouterWith(repo, h)

		storePassword(t, repo, "dashboard-pass")
		login := postLogin(t, h, "dashboard-pass")
		if login.Code != http.StatusOK {
			t.Fatalf("login status = %d: %s", login.Code, login.Body.String())
		}
		secret := seedProviderCredential(t, repo)

		req := exportKeysRequest()
		for _, c := range login.Result().Cookies() {
			req.AddCookie(c)
		}
		rec := exportKeys(t, router, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("session caller: status = %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), secret) {
			t.Errorf("session caller lost the raw credential: %s", rec.Body.String())
		}
	})

	t.Run("login disabled local install with no credentials", func(t *testing.T) {
		repo, cleanup := setupTestDB(t)
		defer cleanup()
		if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
			t.Fatalf("disable requireLogin: %v", err)
		}
		router := setupTestRouter(repo)

		secret := seedProviderCredential(t, repo)

		rec := exportKeys(t, router, exportKeysRequest())
		if rec.Code != http.StatusOK {
			t.Fatalf("anonymous caller on a login-disabled install: status = %d: %s", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), secret) {
			t.Errorf("login-disabled install lost the raw credential: %s", rec.Body.String())
		}
	})
}
