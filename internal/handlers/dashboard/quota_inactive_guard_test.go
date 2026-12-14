package dashboard

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"9router/proxy/internal/auth"
	"9router/proxy/internal/db"
)

// insertUsageConn seeds a provider connection with an explicit isActive flag.
func insertUsageConn(t *testing.T, repo *db.Repo, id, provider, authType, data string, active bool) {
	t.Helper()
	activeFlag := 1
	if !active {
		activeFlag = 0
	}
	_, err := repo.RawDB().Exec(
		`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
		 VALUES (?, ?, ?, ?, '', 1, ?, ?, '2026-07-18T00:00:00Z', '2026-07-18T00:00:00Z')`,
		id, provider, authType, id, activeFlag, data)
	if err != nil {
		t.Fatalf("seed connection %s: %v", id, err)
	}
}

// Issue #2396 (9router-pro v0.5.109-pro.16, operator behaviour): the quota
// endpoints must REFUSE an inactive connection with a typed error before any
// upstream call, not spend a refresh/fetch or answer a silent zero-quota
// payload.
func TestQuotaEndpointsRefuseInactiveConnections(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"cedar_ember":{"eligible":true,"grants":[]},"credits":[],"available_count":0}`))
	}))
	defer srv.Close()

	prevUsage := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = prevUsage }()
	pointCodexResetURLs(t, srv.URL)

	insertUsageConn(t, repo, "claude-off", "claude", "oauth", claudeOAuthData("tok-1", "org-123"), false)
	insertUsageConn(t, repo, "codex-off", "codex", "oauth", codexOAuthData("tok-2", "acct-1"), false)

	t.Run("claude reset credits list refuses an inactive connection", func(t *testing.T) {
		before := hits.Load()
		req := httptest.NewRequest(http.MethodGet, "/api/usage/claude-off/claude-reset-credits", nil)
		req.Header.Set(cliTokenHeader, auth.CLIToken())
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("turned off")) {
			t.Errorf("body = %s, want a turned-off refusal", rec.Body.String())
		}
		if hits.Load() != before {
			t.Errorf("upstream was called for an inactive connection")
		}
	})

	t.Run("codex reset consume refuses an inactive connection", func(t *testing.T) {
		before := hits.Load()
		req := httptest.NewRequest(http.MethodPost, "/api/usage/codex-off/reset-credits/consume",
			bytes.NewReader([]byte(`{"selectionToken":"c1"}`)))
		req.Header.Set(cliTokenHeader, auth.CLIToken())
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("turned off")) {
			t.Errorf("body = %s, want a turned-off refusal", rec.Body.String())
		}
		if hits.Load() != before {
			t.Errorf("upstream was called for an inactive connection")
		}
	})

	t.Run("per-connection usage refuses an inactive connection", func(t *testing.T) {
		before := hits.Load()
		req := httptest.NewRequest(http.MethodGet, "/api/usage/claude-off", nil)
		req.Header.Set(cliTokenHeader, auth.CLIToken())
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400: %s", rec.Code, rec.Body.String())
		}
		if !bytes.Contains(rec.Body.Bytes(), []byte("turned off")) {
			t.Errorf("body = %s, want a turned-off refusal", rec.Body.String())
		}
		if hits.Load() != before {
			t.Errorf("upstream was called for an inactive connection")
		}
	})
}

// Control: the ACTIVE twin of each connection still works, so the refusal is
// about activity alone.
func TestQuotaEndpointsAnswerForActiveConnections(t *testing.T) {
	repo, cleanup := setupSettingsTestDB(t)
	defer cleanup()
	router := setupTestRouter(repo)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"cedar_ember":{"eligible":true,"grants":[]},"credits":[],"available_count":0}`))
	}))
	defer srv.Close()

	prevUsage := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = prevUsage }()

	insertUsageConn(t, repo, "claude-on", "claude", "oauth", claudeOAuthData("tok-1", "org-123"), true)

	req := httptest.NewRequest(http.MethodGet, "/api/usage/claude-on/claude-reset-credits", nil)
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("active connection list = %d, want 200: %s", rec.Code, rec.Body.String())
	}

	req = httptest.NewRequest(http.MethodGet, "/api/usage/claude-on", nil)
	req.Header.Set(cliTokenHeader, auth.CLIToken())
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("active connection usage = %d, want 200: %s", rec.Code, rec.Body.String())
	}
}
