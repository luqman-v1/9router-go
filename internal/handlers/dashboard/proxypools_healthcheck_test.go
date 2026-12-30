package dashboard

import (
	"testing"

	json "encoding/json/v2"
	"net/http"
	"net/http/httptest"

	"9router/proxy/internal/db"
)

// The single-run slot: a second click while a run is in flight is refused,
// and the slot is released exactly once when the run finishes.
func TestProxyPoolHealthJobSingleRunAndSnapshot(t *testing.T) {
	resetProxyPoolHealthJobForTest()
	defer resetProxyPoolHealthJobForTest()

	if !proxyPoolHealth.start(3) {
		t.Fatal("first start must claim the slot")
	}
	if proxyPoolHealth.start(3) {
		t.Fatal("second start must be refused while the first runs")
	}

	proxyPoolHealth.record(proxyPoolHealthResult{PoolID: "a", Success: true, Status: "passed", Latency: 12})
	proxyPoolHealth.record(proxyPoolHealthResult{PoolID: "b", Success: false, Status: "failed", Error: "dial refused"})

	snap := proxyPoolHealth.snapshot()
	if snap["running"] != true || snap["completed"] != 2 || snap["passed"] != 1 || snap["failed"] != 1 {
		t.Errorf("mid-run snapshot = %v, want running completed=2 passed=1 failed=1", snap)
	}
	if _, ok := snap["finishedAt"]; ok {
		t.Error("a running job must not report finishedAt")
	}

	proxyPoolHealth.finish()
	snap = proxyPoolHealth.snapshot()
	if snap["running"] != false {
		t.Errorf("finished snapshot running = %v, want false", snap["running"])
	}
	if _, ok := snap["finishedAt"]; !ok {
		t.Error("a finished job must report finishedAt")
	}

	resetProxyPoolHealthJobForTest()
	snap = proxyPoolHealth.snapshot()
	if snap["running"] != false || snap["completed"] != 0 || snap["total"] != 0 {
		t.Errorf("reset snapshot = %v, want an idle job", snap)
	}
	if results, _ := snap["results"].([]any); len(results) != 0 {
		t.Errorf("reset results = %v, want empty", results)
	}
}

// The persistence contract of a health check: it marks status, latency and
// timestamps, deactivates on failure, and never writes isActive=true — the
// 9router-pro v0.5.109-pro.16 rule the background run and the single-pool
// endpoint share.
func TestPersistProxyPoolHealthNeverReactivates(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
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
	h := NewDashboardHandler(repo)

	disabledFlag := false
	disabled, err := repo.InsertProxyPool(db.ProxyPoolData{
		Name: "Disabled", ProxyURL: "http://127.0.0.1:7890", Type: "http",
		IsActive: &disabledFlag,
	})
	if err != nil {
		t.Fatalf("insert disabled pool: %v", err)
	}
	disabledID, _ := disabled["id"].(string)
	active, err := repo.InsertProxyPool(db.ProxyPoolData{
		Name: "Active", ProxyURL: "http://127.0.0.1:7890", Type: "http",
	})
	if err != nil {
		t.Fatalf("insert active pool: %v", err)
	}
	activeID, _ := active["id"].(string)

	// A passing check on the disabled pool records the pass and leaves the
	// operator's decision alone.
	h.persistProxyPoolHealth(disabledID, true, 42, "")
	pool, err := repo.GetProxyPool(disabledID)
	if err != nil {
		t.Fatalf("read disabled pool: %v", err)
	}
	if pool.IsActive {
		t.Error("a passing health check reactivated an operator-disabled pool")
	}

	// A failing check on the active pool marks it failed and drops it out of
	// rotation.
	h.persistProxyPoolHealth(activeID, false, 0, "dial refused")
	pool, err = repo.GetProxyPool(activeID)
	if err != nil {
		t.Fatalf("read active pool: %v", err)
	}
	if pool.IsActive {
		t.Error("a failing health check must deactivate the pool")
	}

	// The recorded state is queryable through the list endpoint.
	router := setupTestRouter(repo)
	req := httptest.NewRequest(http.MethodGet, "/api/proxy-pools", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list pools: status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode pool list: %v", err)
	}
	rows, _ := out["proxyPools"].([]any)
	if len(rows) != 2 {
		t.Fatalf("list returned %d pools, want 2", len(rows))
	}
	var row map[string]any
	for _, v := range rows {
		m, _ := v.(map[string]any)
		if m["name"] == "Active" {
			row = m
		}
	}
	if row == nil {
		t.Fatalf("the Active pool is missing from the list: %v", rows)
	}
	if row["testStatus"] != "failed" {
		t.Errorf("failed pool testStatus = %v, want failed", row["testStatus"])
	}
}
