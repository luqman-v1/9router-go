package handlers

import (
	"bytes"
	"database/sql"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
	"9router/proxy/internal/dbtest"
)

func setupTestDB(t *testing.T) (*sql.DB, func()) {
	tmpFile, err := os.CreateTemp("", "test_router_*.sqlite")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	tmpFile.Close()

	database, err := db.OpenDatabase(tmpFile.Name())
	if err != nil {
		os.Remove(tmpFile.Name())
		t.Fatalf("OpenDatabase failed: %v", err)
	}
	if err := dbtest.CreateTables(database); err != nil {
		database.Close()
		os.Remove(tmpFile.Name())
		t.Fatalf("CreateTables failed: %v", err)
	}

	cleanup := func() {
		database.Close()
		os.Remove(tmpFile.Name())
	}
	return database, cleanup
}

func TestSetupRoutes(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupRoutes(r, repo, nil)

	req := httptest.NewRequest("POST", "/chat/completions", nil)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code == http.StatusMethodNotAllowed || w.Code == http.StatusNotFound {
		t.Errorf("expected /chat/completions route to be registered, got status %d", w.Code)
	}
}
func TestSetupRoutes_OAuthEndpointsMounted(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupRoutes(r, repo, nil)

	endpoints := []struct {
		method string
		path   string
	}{
		{"POST", "/api/oauth/freebuff/initiate"},
		{"POST", "/api/oauth/freebuff/poll"},
		{"GET", "/api/oauth/freebuff/session"},
		{"POST", "/api/oauth/freebuff/session/switch"},
		{"GET", "/api/oauth/antigravity/authorize"},
		{"POST", "/api/oauth/antigravity/exchange"},
	}

	for _, ep := range endpoints {
		req := httptest.NewRequest(ep.method, ep.path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusNotFound {
			t.Errorf("expected %s %s route to be registered, got 404", ep.method, ep.path)
		}
	}
}

func TestSetupServerRouter_PprofUnauthenticated(t *testing.T) {
	t.Setenv("PPROF_ENABLED", "true")
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	paths := []string{
		"/debug/pprof/",
		"/debug/pprof/cmdline",
		"/debug/pprof/profile",
		"/debug/pprof/symbol",
		"/debug/pprof/trace",
		"/debug/pprof/heap",
		"/debug/pprof/goroutine",
	}

	// 1. Anonymous request must be rejected with 401 Unauthorized (issue #126)
	for _, path := range paths {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected anonymous %s to return 401 Unauthorized when PPROF_ENABLED=true, got %d", path, w.Code)
		}
	}

	// 2. Client API key must also be rejected with 401 Unauthorized (RequireAdminAuth rejects API keys)
	for _, path := range paths {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Authorization", "Bearer sk-test-client-key")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected client API key on %s to return 401 Unauthorized, got %d", path, w.Code)
		}
	}
}

func TestSetupServerRouter_PprofAuthenticated(t *testing.T) {
	t.Setenv("PPROF_ENABLED", "true")
	t.Setenv("JWT_SECRET", "router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}

	paths := []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/goroutine"}

	// 1. Valid admin session cookie -> 200 OK
	for _, path := range paths {
		req := httptest.NewRequest("GET", path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected admin session cookie on %s to return 200 OK, got %d", path, w.Code)
		}
	}

	// 2. Valid CLI token -> 200 OK
	for _, path := range paths {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set(auth.CLITokenHeader, auth.CLIToken())
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected CLI token on %s to return 200 OK, got %d", path, w.Code)
		}
	}
}

func TestSetupServerRouter_PprofDisabledByDefault(t *testing.T) {
	t.Setenv("PPROF_ENABLED", "false")
	t.Setenv("JWT_SECRET", "router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}

	for _, path := range []string{"/debug/pprof/", "/debug/pprof/cmdline", "/debug/pprof/profile"} {
		// Anonymous request -> 404
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("expected anonymous %s to return 404 Not Found by default, got %d", path, w.Code)
		}

		// Authenticated request -> 404 (not mounted at all)
		authReq := httptest.NewRequest("GET", path, nil)
		authReq.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		authW := httptest.NewRecorder()
		r.ServeHTTP(authW, authReq)
		if authW.Code != http.StatusNotFound {
			t.Errorf("expected authenticated %s to return 404 Not Found by default, got %d", path, authW.Code)
		}
	}
}
func TestSetupServerRouter_VersionPublic(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// Sidebar polls /api/version on every dashboard page including /login,
	// before any session or API key exists (upstream PUBLIC_API_PATHS).
	for _, path := range []string{"/version", "/api/version", "/api/version/status", "/api/version/check"} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusUnauthorized || w.Code == http.StatusNotFound {
			t.Errorf("expected %s to be public, got %d", path, w.Code)
		}
	}
}

func TestSetupServerRouter_SPARoutes(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// Unauthenticated with no settings row: login is required, so /dashboard
	// pages redirect to /login (upstream dashboardGuard) while the other SPA
	// aliases still serve the shell (the SPA shows the login screen itself).
	guardedPaths := []string{
		"/dashboard",
		"/dashboard/combos",
		"/dashboard/providers",
		"/dashboard/terminal",
		"/dashboard/usage",
		"/dashboard/quota",
	}
	for _, p := range guardedPaths {
		req := httptest.NewRequest("GET", p, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusFound {
			t.Errorf("expected GET %s to redirect to /login, got %d", p, w.Code)
		}
		if loc := w.Header().Get("Location"); loc != "/login" {
			t.Errorf("expected GET %s Location /login, got %q", p, loc)
		}
	}

	spaPaths := []string{
		"/login",
		"/connections",
		"/combos",
		"/analytics",
		"/terminal",
		"/keys",
		"/settings",
		"/providers",
		"/usage",
		"/quota",
	}
	for _, p := range spaPaths {
		req := httptest.NewRequest("GET", p, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected GET %s to return 200, got %d (Location: %s): %s", p, w.Code, w.Header().Get("Location"), w.Body.String())
		}
	}

	// Ensure static assets work
	reqAsset := httptest.NewRequest("GET", "/providers/anthropic.png", nil)
	wAsset := httptest.NewRecorder()
	r.ServeHTTP(wAsset, reqAsset)
	if wAsset.Code != http.StatusOK {
		t.Errorf("expected GET /providers/anthropic.png to return 200, got %d", wAsset.Code)
	}

	// PWA shell files referenced by index.html must be served at root
	for _, p := range []string{"/sw.js", "/manifest.webmanifest", "/manifest.json"} {
		req := httptest.NewRequest("GET", p, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("expected GET %s to return 200, got %d", p, w.Code)
		}
	}

	// Ensure non-existent static assets return 404
	reqMissing := httptest.NewRequest("GET", "/assets/missing.js", nil)
	wMissing := httptest.NewRecorder()
	r.ServeHTTP(wMissing, reqMissing)
	if wMissing.Code != http.StatusNotFound {
		t.Errorf("expected GET /assets/missing.js to return 404, got %d", wMissing.Code)
	}

	// Ensure API endpoints like /api/settings are NOT shadowed by SPA handler
	reqAPI := httptest.NewRequest("GET", "/api/settings", nil)
	wAPI := httptest.NewRecorder()
	r.ServeHTTP(wAPI, reqAPI)
	// When no API keys exist in test DB, RequireApiKey allows or denies based on settings
	if wAPI.Code == http.StatusNotFound {
		t.Errorf("expected /api/settings to be handled by API handler, not 404")
	}
}

func TestConsoleLogsRoutesUseDashboardSessionGate(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	anonymous := httptest.NewRequest(http.MethodGet, "/api/translator/console-logs", nil)
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, anonymous)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous console request status = %d", rec.Code)
	}

	var body map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error: %v", err)
	}
	if body["error"]["message"] == "" {
		t.Fatalf("missing nested error message: %s", rec.Body.String())
	}
	// A valid engine key must not unlock operational logs.
	keyReq := httptest.NewRequest(http.MethodGet, "/api/translator/console-logs", nil)
	keyReq.Header.Set("Authorization", "Bearer test-api-key")
	if _, err := database.Exec(`INSERT INTO apiKeys (id, key, name, isActive, createdAt) VALUES ('console-test', 'test-api-key', 'test', 1, '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("seed key: %v", err)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, keyReq)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("engine key console request status = %d", rec.Code)
	}

	// requireLogin=false matches upstream's permissive dashboard guard.
	if err := repo.UpdateSettingsRaw(map[string]any{"requireLogin": false}); err != nil {
		t.Fatalf("update settings: %v", err)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/translator/console-logs", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("open dashboard console request status = %d", rec.Code)
	}
}

// TestSetupServerRouter_ModelTestDashboardSession — POST /api/models/test is a
// dashboard endpoint (upstream src/app/api/models/test/route.js behind
// dashboardGuard): a valid login session must pass the guard, an anonymous
// request must still get 401.
func TestSetupServerRouter_ModelTestDashboardSession(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// requireLogin defaults to on when no settings row exists.
	anon := httptest.NewRequest(http.MethodPost, "/api/models/test", bytes.NewReader([]byte(`{"model":"openai/gpt-4"}`)))
	anon.Header.Set("Content-Type", "application/json")
	anonRec := httptest.NewRecorder()
	r.ServeHTTP(anonRec, anon)
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous /api/models/test status = %d, want 401", anonRec.Code)
	}

	token, err := auth.Sign("router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	sess := httptest.NewRequest(http.MethodPost, "/api/models/test", bytes.NewReader([]byte(`{"model":"openai/gpt-4"}`)))
	sess.Header.Set("Content-Type", "application/json")
	sess.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	sessRec := httptest.NewRecorder()
	r.ServeHTTP(sessRec, sess)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session-authenticated /api/models/test status = %d, want 200 (ping outcome, not auth 401): %s", sessRec.Code, sessRec.Body.String())
	}
}

// TestSetupServerRouter_CLIToolsStatusIsADashboardRead pins that
// /api/cli-tools/all-statuses sits behind RequireDashboardAuth. The SPA calls
// it with the session cookie, never an LLM API key; when it was registered
// inside SetupRoutes (the RequireApiKey group) every dashboard call returned
// 401 and the CLI Tools view bounced back to the endpoint tab.
func TestSetupServerRouter_CLIToolsStatusIsADashboardRead(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// requireLogin defaults to on with no settings row, so anonymous is denied.
	anonRec := httptest.NewRecorder()
	r.ServeHTTP(anonRec, httptest.NewRequest(http.MethodGet, "/api/cli-tools/all-statuses", nil))
	if anonRec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous /api/cli-tools/all-statuses status = %d, want 401: %s", anonRec.Code, anonRec.Body.String())
	}

	token, err := auth.Sign("router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	sess := httptest.NewRequest(http.MethodGet, "/api/cli-tools/all-statuses", nil)
	sess.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	sessRec := httptest.NewRecorder()
	r.ServeHTTP(sessRec, sess)
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session-authenticated /api/cli-tools/all-statuses status = %d, want 200 (not auth 401): %s", sessRec.Code, sessRec.Body.String())
	}
	if !strings.Contains(sessRec.Body.String(), "claude") {
		t.Errorf("expected a per-tool status map, got %s", sessRec.Body.String())
	}
}

// TestSetupServerRouter_CLIToolsStatusAPIKeyAliasUnchanged keeps the unprefixed
// /cli-tools/all-statuses alias on the API-key group, where external callers
// expect it. Moving the /api/ alias out must not drag this one along.
func TestSetupServerRouter_CLIToolsStatusAPIKeyAliasUnchanged(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	// No API key is configured, so the API-key group rejects rather than 404s.
	// A 404 would mean the alias vanished instead of being gated.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cli-tools/all-statuses", nil))
	if rec.Code == http.StatusNotFound {
		t.Fatal("/cli-tools/all-statuses disappeared; it must stay registered on the API-key group")
	}
}

// TestSetupServerRouter_CodexResetCreditsAreLive pins that the reset-credit
// routes are registered on the router the server actually mounts.
//
// They were first added only to dashboard.RegisterRoutes, which the dashboard
// tests use but SetupServerRouter does not — so every handler test passed
// while the real gateway answered 404 and the button did nothing. This is
// the same failure shape as the CLI Tools regression above: a route wired into
// the table the tests exercise rather than the one production mounts.
func TestSetupServerRouter_CodexResetCreditsAreLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	now := "2026-07-18T00:00:00Z"
	if _, err := database.Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES ('codex-1', 'codex', 'oauth', 'Codex', '', 1, 1, ?, ?, ?)`,
		`{"accessToken":"fake","providerSpecificData":{"chatgptAccountId":"acct-1"}}`, now, now,
	); err != nil {
		t.Fatalf("seed connection: %v", err)
	}

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	authed := func(method, path string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, nil)
		req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		return rec
	}

	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/usage/codex-1/reset-credits"},
		{http.MethodPost, "/api/usage/codex-1/reset-credits/consume"},
	} {
		rec := authed(tc.method, tc.path)
		// The token is fake, so the wham call is expected to fail. Anything
		// that is not a 404 proves the route reached the handler; chi's
		// unmatched-route body is the tell.
		if rec.Code == http.StatusNotFound {
			t.Errorf("%s %s is not registered on the production router: %s",
				tc.method, tc.path, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "404 page not found") {
			t.Errorf("%s %s fell through to chi's not-found handler", tc.method, tc.path)
		}
	}

	// Anonymous callers must still be stopped by the dashboard gate rather
	// than reaching the handler.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/usage/codex-1/reset-credits", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("anonymous status = %d, want 401", rec.Code)
	}
}

// TestSetupServerRouter_TunnelRepairOriginIsLive pins the origin-repair route on
// the router the server actually mounts.
//
// It was registered only in dashboard.RegisterRoutes — the table the dashboard
// handler tests use and SetupServerRouter does not — so the handler's own unit
// test passed while every real gateway answered 404 to the dashboard's Repair
// button. Same failure shape as the CLI Tools and codex reset-credits routes
// above: wired into the table the tests exercise, not the one production mounts.
func TestSetupServerRouter_TunnelRepairOriginIsLive(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)

	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	token, err := auth.Sign("router-test-secret", time.Now(), auth.TokenTTL)
	if err != nil {
		t.Fatalf("sign session token: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/tunnel/repair-origin", nil)
	req.AddCookie(&http.Cookie{Name: auth.CookieName, Value: token})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)

	// Without a stored Cloudflare token the handler answers 400 naming it —
	// anything but chi's 404 proves the request reached the handler.
	if rec.Code == http.StatusNotFound {
		t.Errorf("POST /api/tunnel/repair-origin is not registered on the production router: %s",
			rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "404 page not found") {
		t.Error("POST /api/tunnel/repair-origin fell through to chi's not-found handler")
	}
}

// TestSetupServerRouter_CORSPreflightOptionsRoutes pins the preflights a browser
// sends before the CORS-bearing public reads. They are registered outside the
// API-key group on purpose: an OPTIONS request never carries credentials, so a
// blanket passthrough in RequireApiKey was the wrong fix — it opened every
// protected route. Per-path registration keeps the surface at these four.
func TestSetupServerRouter_CORSPreflightOptionsRoutes(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	for _, path := range []string{"/health", "/api/health", "/api/tags", "/tags"} {
		t.Run(path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, path, nil))
			if rec.Code != http.StatusNoContent {
				t.Fatalf("OPTIONS %s status = %d, want 204", path, rec.Code)
			}
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
				t.Errorf("OPTIONS %s Access-Control-Allow-Origin = %q, want *", path, got)
			}
			if got := rec.Header().Get("Access-Control-Allow-Methods"); !strings.Contains(got, "OPTIONS") {
				t.Errorf("OPTIONS %s Access-Control-Allow-Methods = %q, want OPTIONS included", path, got)
			}
		})
	}

	// The public GET half has to carry the same headers, or a cross-origin read
	// fails even though its preflight passed. /api/tags and /tags sit inside the
	// API-key group, so an anonymous GET there is a 401 and its CORS headers are
	// irrelevant — only the preflight is pinned for them above.
	for _, path := range []string{"/health", "/api/health"} {
		t.Run("GET "+path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
			if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "*" {
				t.Errorf("GET %s Access-Control-Allow-Origin = %q, want *", path, got)
			}
		})
	}
}

// The per-path preflights must not become a general bypass: an OPTIONS on a
// route that is not one of those four still goes through RequireApiKey.
func TestSetupServerRouter_OptionsDoesNotBypassApiKeyElsewhere(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/chat/completions", nil))
	if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("OPTIONS /chat/completions status = %d, want 401 (auth still enforced) or 405", rec.Code)
	}
}

// TestSetupServerRouter_SSOLoginRoutesArePublic pins that the SSO browser flows
// and SP metadata answer an anonymous caller even when requireLogin is on.
// Mounting them under RequireDashboardAuth 401'd the browser at the one moment
// they are needed, so the gate has to be asserted by route identity — "not
// 401" alone passes for a no-op handler or a route that was never registered.
func TestSetupServerRouter_SSOLoginRoutesArePublic(t *testing.T) {
	t.Setenv("JWT_SECRET", "router-test-secret")

	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupServerRouter(r, repo, nil)

	for _, tc := range []struct {
		name         string
		method, path string
		wantStatus   int
		assertMarker func(t *testing.T, rec *httptest.ResponseRecorder)
	}{
		{
			name:       "saml metadata carries an EntityDescriptor",
			method:     http.MethodGet,
			path:       "/api/auth/saml/metadata",
			wantStatus: http.StatusOK,
			assertMarker: func(t *testing.T, rec *httptest.ResponseRecorder) {
				if !strings.Contains(rec.Body.String(), "<md:EntityDescriptor") {
					t.Errorf("expected <md:EntityDescriptor in body, got: %s", rec.Body.String())
				}
			},
		},
		{
			name:       "oidc start redirects to the login page when unconfigured",
			method:     http.MethodGet,
			path:       "/api/auth/oidc/start",
			wantStatus: http.StatusFound,
			assertMarker: func(t *testing.T, rec *httptest.ResponseRecorder) {
				loc := rec.Header().Get("Location")
				if !strings.Contains(loc, "login?error=oidc_not_configured") {
					t.Errorf("expected Location with oidc_not_configured, got: %s", loc)
				}
			},
		},
		{
			name:       "oidc callback redirects with an error rather than 404",
			method:     http.MethodGet,
			path:       "/api/auth/oidc/callback",
			wantStatus: http.StatusFound,
			assertMarker: func(t *testing.T, rec *httptest.ResponseRecorder) {
				if loc := rec.Header().Get("Location"); !strings.Contains(loc, "login?error=") {
					t.Errorf("expected Location redirect, got: %s", loc)
				}
			},
		},
		{
			name:       "saml start redirects to the login page when unconfigured",
			method:     http.MethodGet,
			path:       "/api/auth/saml/start",
			wantStatus: http.StatusFound,
			assertMarker: func(t *testing.T, rec *httptest.ResponseRecorder) {
				loc := rec.Header().Get("Location")
				if !strings.Contains(loc, "login?error=saml_not_configured") {
					t.Errorf("expected Location with saml_not_configured, got: %s", loc)
				}
			},
		},
		{
			name:       "saml acs answers the browser rather than 401",
			method:     http.MethodPost,
			path:       "/api/auth/saml/acs",
			wantStatus: http.StatusFound,
			assertMarker: func(t *testing.T, rec *httptest.ResponseRecorder) {
				if loc := rec.Header().Get("Location"); !strings.Contains(loc, "login?error=") {
					t.Errorf("expected Location redirect, got: %s", loc)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			r.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
			if rec.Code == http.StatusUnauthorized {
				t.Fatalf("anonymous %s %s was blocked with 401, want public access", tc.method, tc.path)
			}
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d (body: %s)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			tc.assertMarker(t, rec)
		})
	}

	// The settings probes are admin reads and must stay behind the gate.
	for _, path := range []string{"/api/auth/oidc/test", "/api/auth/saml/test"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("anonymous POST %s status = %d, want 401 (admin read stays gated)", path, rec.Code)
		}
	}
}

// TestSetupRoutes_AudioTranslationsRegistered asserts both spellings of the
// translations route exist in the real route table. The media unit tests call
// the handler directly, so without this a dropped r.Post leaves them green.
func TestSetupRoutes_AudioTranslationsRegistered(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupRoutes(r, repo, nil)

	for _, path := range []string{"/v1/audio/translations", "/audio/translations"} {
		req := httptest.NewRequest("POST", path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusMethodNotAllowed || w.Code == http.StatusNotFound {
			t.Errorf("expected %s to be registered, got status %d", path, w.Code)
		}
	}
}

// TestSetupRoutes_MeSelfServiceRegistered pins both spellings of the
// self-service reads. The bare /v1 form is the documented path; RequestLogger
// strips the prefix before routing, so a router without that middleware (this
// one) only reaches the handler through the explicit /v1 registration.
func TestSetupRoutes_MeSelfServiceRegistered(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()

	repo := db.NewRepo(database)
	r := chi.NewRouter()
	SetupRoutes(r, repo, nil)

	for _, path := range []string{
		"/me/status", "/v1/me/status", "/me/sessions", "/v1/me/sessions",
	} {
		req := httptest.NewRequest("GET", path, nil)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code == http.StatusMethodNotAllowed || w.Code == http.StatusNotFound {
			t.Errorf("expected %s to be registered, got status %d", path, w.Code)
		}
	}
}
