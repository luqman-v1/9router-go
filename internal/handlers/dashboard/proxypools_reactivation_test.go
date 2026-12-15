package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"
	"testing"

	"9router/proxy/internal/db"
)

func setupProxypoolsTable(t *testing.T, repo *db.Repo) {
	t.Helper()
	if _, err := repo.RawDB().Exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("failed to create proxyPools table: %v", err)
	}
}

// proxypoolsIsActive reads the column straight from the row: GetProxyPool
// consults a package-level cache that only a mutation invalidates, so a raw
// read is the state the rotation layer would actually see.
func proxypoolsIsActive(t *testing.T, repo *db.Repo, id string) int {
	t.Helper()
	var active int
	if err := repo.RawDB().QueryRow(`SELECT isActive FROM proxyPools WHERE id = ?`, id).Scan(&active); err != nil {
		t.Fatalf("read isActive for %s: %v", id, err)
	}
	return active
}

// 9router-pro v0.5.109-pro.16: a health check is information, never a
// re-enable. A pool the operator disabled must stay disabled even when the
// relay it points at answers perfectly.
func TestTestProxyPoolNeverReactivatesDisabledPool(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	setupProxypoolsTable(t, repo)

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer relay.Close()

	router := setupTestRouter(repo)

	bodyBytes, _ := json.Marshal(map[string]any{
		"name":     "Vercel Relay",
		"proxyUrl": relay.URL,
		"type":     "vercel",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/proxy-pools", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create pool expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var pool map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pool); err != nil {
		t.Fatalf("decode created pool: %v", err)
	}
	poolID, _ := pool["id"].(string)
	if poolID == "" {
		t.Fatalf("created pool has no id: %v", pool)
	}

	// The operator disables the pool; the relay behind it is healthy.
	disableBody, _ := json.Marshal(map[string]any{"isActive": false})
	req = httptest.NewRequest(http.MethodPut, "/api/proxy-pools/"+poolID, bytes.NewReader(disableBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable pool expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if active := proxypoolsIsActive(t, repo, poolID); active != 0 {
		t.Fatalf("disable did not stick: isActive = %d, want 0", active)
	}

	req = httptest.NewRequest(http.MethodPost, "/api/proxy-pools/"+poolID+"/test", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("test pool expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var result map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode test result: %v", err)
	}
	if result["success"] != true {
		t.Fatalf("healthy relay must still report success=true, got %v", result)
	}

	// The invariant: the passing check left the operator's decision alone.
	if active := proxypoolsIsActive(t, repo, poolID); active != 0 {
		t.Errorf("a passing health check reactivated an operator-disabled pool: isActive = %d, want 0", active)
	}

	// The operator's own toggle still works, so the disable is not sticky
	// against the API — only against health checks.
	enableBody, _ := json.Marshal(map[string]any{"isActive": true})
	req = httptest.NewRequest(http.MethodPut, "/api/proxy-pools/"+poolID, bytes.NewReader(enableBody))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("re-enable pool expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if active := proxypoolsIsActive(t, repo, poolID); active != 1 {
		t.Errorf("operator re-enable failed: isActive = %d, want 1", active)
	}
}

// A failing check still drops the pool out of rotation: the reactivation
// fix must not cost the deactivation half of the contract.
func TestTestRelayPoolFailureStillDeactivates(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	setupProxypoolsTable(t, repo)

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer bad.Close()

	router := setupTestRouter(repo)

	bodyBytes, _ := json.Marshal(map[string]any{
		"name":     "Broken Relay",
		"proxyUrl": bad.URL,
		"type":     "cloudflare",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/proxy-pools", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create pool expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var pool map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pool); err != nil {
		t.Fatalf("decode created pool: %v", err)
	}
	poolID, _ := pool["id"].(string)

	req = httptest.NewRequest(http.MethodPost, "/api/proxy-pools/"+poolID+"/test", nil)
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	var result map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode test result: %v", err)
	}
	if result["success"] != false {
		t.Fatalf("broken relay must report success=false, got %v", result)
	}
	if active := proxypoolsIsActive(t, repo, poolID); active != 0 {
		t.Errorf("a failing health check must deactivate the pool: isActive = %d, want 0", active)
	}
}
