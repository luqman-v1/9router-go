package dashboard

import (
	"bytes"
	json "encoding/json/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// closedProxyURL returns an http URL on a port nothing listens on, so a
// probe through it is refused at dial time — the deterministic local
// failure case for a proxy pool.
func closedProxyURL(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve closed port: %v", err)
	}
	addr := l.Addr().String()
	_ = l.Close()
	return "http://" + addr
}

// testAllSnapshot reads GET /api/proxy-pools/test-all and decodes it.
func testAllSnapshot(t *testing.T, router http.Handler) map[string]any {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/proxy-pools/test-all", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/proxy-pools/test-all: status %d: %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode test-all snapshot: %v", err)
	}
	return out
}

// startTestAll clicks the bulk button and returns the recorder.
func startTestAll(t *testing.T, router http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/proxy-pools/test-all", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	return rec
}

// drainTestAll waits for the background run to release the slot, so a later
// click in the same test starts a fresh run instead of reading 409.
func drainTestAll(t *testing.T, router http.Handler) map[string]any {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		snap := testAllSnapshot(t, router)
		if running, _ := snap["running"].(bool); !running {
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatalf("background health check never finished: %v", snap)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func createProxypoolForTestAll(t *testing.T, router http.Handler, name, proxyURL, poolType string) string {
	t.Helper()
	bodyBytes, _ := json.Marshal(map[string]any{
		"name":     name,
		"proxyUrl": proxyURL,
		"type":     poolType,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/proxy-pools", bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create pool %s: status %d: %s", name, rec.Code, rec.Body.String())
	}
	var pool map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &pool); err != nil {
		t.Fatalf("decode created pool %s: %v", name, err)
	}
	id, _ := pool["id"].(string)
	if id == "" {
		t.Fatalf("created pool %s has no id: %v", name, pool)
	}
	return id
}

func setProxypoolActive(t *testing.T, router http.Handler, id string, active bool) {
	t.Helper()
	bodyBytes, _ := json.Marshal(map[string]any{"isActive": active})
	req := httptest.NewRequest(http.MethodPut, "/api/proxy-pools/"+id, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("set pool %s isActive=%v: status %d: %s", id, active, rec.Code, rec.Body.String())
	}
}

func proxypoolActiveForTest(t *testing.T, repo *db.Repo, id string) int {
	t.Helper()
	var active int
	if err := repo.RawDB().QueryRow(`SELECT isActive FROM proxyPools WHERE id = ?`, id).Scan(&active); err != nil {
		t.Fatalf("read isActive for %s: %v", id, err)
	}
	return active
}

// 9router-pro v0.5.104-pro.6: one click tests every pool in the background.
// The run reports progress, deactivates the pools that failed, leaves the
// pools that passed alone — including a pool the operator had disabled,
// which a health check must never re-enable (pro.16).
func TestProxyPoolTestAllBackgroundRun(t *testing.T) {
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

	// The probe target doubles as the "proxy": the pool transport forwards a
	// plain GET to this same server, so a 200 here means the pool passes —
	// exactly the dual-probe shape the single-pool endpoint uses, pointed at
	// a local address. A pool pointing at a closed port is the failure case:
	// the dial is refused before any probe URL is reached.
	//
	// The good pool's probe blocks on release: the run stays in flight while
	// the second-click 409 is asserted, instead of racing a four-pool
	// fan-out that can finish before the click arrives. A closed channel
	// (and the timeout guard, so a stalled gate fails this test rather than
	// the suite) lets every later probe through.
	release := make(chan struct{})
	probe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-time.After(30 * time.Second):
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer probe.Close()

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer relay.Close()

	h := NewDashboardHandler(repo)
	h.PrimaryProbeURL = probe.URL + "/primary"
	h.SecondaryProbeURL = probe.URL + "/secondary"
	router := setupTestRouterWith(repo, h)

	goodHTTP := createProxypoolForTestAll(t, router, "Good HTTP", probe.URL, "http")
	deadHTTP := createProxypoolForTestAll(t, router, "Dead HTTP", closedProxyURL(t), "http")
	goodRelay := createProxypoolForTestAll(t, router, "Good Relay", relay.URL, "vercel")
	disabledRelay := createProxypoolForTestAll(t, router, "Disabled Relay", relay.URL, "vercel")
	setProxypoolActive(t, router, disabledRelay, false)

	rec := startTestAll(t, router)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("POST /api/proxy-pools/test-all: status %d, want 202: %s", rec.Code, rec.Body.String())
	}
	var started map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &started); err != nil {
		t.Fatalf("decode 202 body: %v", err)
	}
	if started["running"] != true || started["total"] != float64(4) {
		t.Errorf("202 body = %v, want running=true total=4", started)
	}

	// A second click while the run is in flight reports progress instead of
	// starting a second fan-out over the same pools.
	if again := startTestAll(t, router); again.Code != http.StatusConflict {
		t.Errorf("second click: status %d, want 409", again.Code)
	}

	close(release)
	snap := drainTestAll(t, router)
	if snap["running"] != false || snap["completed"] != float64(4) || snap["total"] != float64(4) {
		t.Errorf("finished run = %v, want running=false completed=4 total=4", snap)
	}
	if snap["passed"] != float64(3) || snap["failed"] != float64(1) {
		t.Errorf("finished run counts = passed %v failed %v, want 3/1", snap["passed"], snap["failed"])
	}
	results, _ := snap["results"].([]any)
	if len(results) != 4 {
		t.Fatalf("run recorded %d results, want 4", len(results))
	}
	byPool := map[string]map[string]any{}
	for _, v := range results {
		m, _ := v.(map[string]any)
		id, _ := m["poolId"].(string)
		byPool[id] = m
	}
	if got := byPool[goodHTTP]; got == nil || got["success"] != true || got["status"] != "passed" {
		t.Errorf("good HTTP pool result = %v, want success", got)
	}
	if got := byPool[deadHTTP]; got == nil || got["success"] != false || got["status"] != "failed" {
		t.Errorf("dead HTTP pool result = %v, want failure", got)
	}
	if got := byPool[goodRelay]; got == nil || got["success"] != true {
		t.Errorf("good relay pool result = %v, want success", got)
	}
	if got := byPool[disabledRelay]; got == nil || got["success"] != true {
		t.Errorf("disabled relay pool result = %v, want success", got)
	}

	// Deactivation follows the failure; the operator's disable survives the
	// pass.
	if active := proxypoolActiveForTest(t, repo, deadHTTP); active != 0 {
		t.Errorf("failed pool isActive = %d, want 0 (deactivated)", active)
	}
	if active := proxypoolActiveForTest(t, repo, disabledRelay); active != 0 {
		t.Errorf("operator-disabled pool isActive = %d, want 0 (a health check must not re-enable it)", active)
	}
	if active := proxypoolActiveForTest(t, repo, goodRelay); active != 1 {
		t.Errorf("passing active pool isActive = %d, want 1 (untouched)", active)
	}
	if active := proxypoolActiveForTest(t, repo, goodHTTP); active != 1 {
		t.Errorf("passing active pool isActive = %d, want 1 (untouched)", active)
	}

	// The slot is released: a later click starts a fresh run rather than
	// reading 409 forever.
	if again := startTestAll(t, router); again.Code != http.StatusAccepted {
		t.Errorf("click after the run finished: status %d, want 202", again.Code)
	}
	drainTestAll(t, router)
}
