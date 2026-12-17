package dashboard

import (
	json "encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"9router/proxy/internal/db"
)

// Operator system-status summary (issue #2662, ported from 9router-pro
// v0.5.109-pro.29's /api/monitoring route): one GET that aggregates host
// stats, entity counts, 7-day usage, the fastest provider and breaker/DB
// health. Names and numbers only — a raw key value must never leave the
// server.

// seedMonitoringFixture creates the tables the summary reads that the shared
// fixture lacks, then seeds one small install: three connections (two live),
// a custom provider node, two proxy pools, a combo, one client key, 7-day
// usage on two providers and latency observations on three. It returns an
// exec helper so a test can seed more rows after the first read.
func seedMonitoringFixture(t *testing.T, repo *db.Repo) func(string, ...any) {
	t.Helper()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := repo.RawDB().Exec(q, args...); err != nil {
			t.Fatalf("seed %q: %v", q, err)
		}
	}
	exec(`CREATE TABLE IF NOT EXISTS proxyPools (
		id TEXT PRIMARY KEY,
		isActive INTEGER DEFAULT 1,
		testStatus TEXT,
		data TEXT NOT NULL,
		createdAt TEXT NOT NULL,
		updatedAt TEXT NOT NULL
	);`)
	exec(`CREATE TABLE IF NOT EXISTS usageHistory (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		timestamp TEXT NOT NULL,
		provider TEXT,
		model TEXT,
		connectionId TEXT,
		apiKey TEXT,
		endpoint TEXT,
		promptTokens INTEGER DEFAULT 0,
		completionTokens INTEGER DEFAULT 0,
		cost REAL DEFAULT 0,
		status TEXT,
		tokens TEXT,
		meta TEXT,
		clientKey TEXT DEFAULT ''
	);`)
	exec(`CREATE TABLE IF NOT EXISTS requestDetails (
		id TEXT PRIMARY KEY,
		timestamp TEXT NOT NULL,
		provider TEXT,
		model TEXT,
		connectionId TEXT,
		status TEXT,
		data TEXT
	);`)

	ts := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	for _, row := range []struct {
		id, provider, name string
		active             int
	}{
		{"conn-openai-1", "openai", "OpenAI One", 1},
		{"conn-openai-2", "openai", "OpenAI Two", 0},
		{"conn-anthropic-1", "anthropic", "Anthropic One", 1},
	} {
		exec(`INSERT INTO providerConnections (id, provider, authType, name, isActive, data, createdAt, updatedAt)
			VALUES (?, ?, 'apikey', ?, ?, '{}', ?, ?)`, row.id, row.provider, row.name, row.active, ts, ts)
	}
	exec(`INSERT INTO providerNodes (id, type, name, data, createdAt, updatedAt)
		VALUES ('openai-compatible-chat-abc', 'openai-compatible', 'My Node', '{}', ?, ?)`, ts, ts)
	exec(`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
		VALUES ('pool-1', 1, '', '{"proxyUrl":"http://10.0.0.1:8080 http://10.0.0.2:8080"}', ?, ?)`, ts, ts)
	exec(`INSERT INTO proxyPools (id, isActive, testStatus, data, createdAt, updatedAt)
		VALUES ('pool-2', 0, '', '{"proxyUrl":"http://10.0.0.3:8080"}', ?, ?)`, ts, ts)
	exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		VALUES ('combo-1', 'MyCombo', 'llm', '[]', ?, ?)`, ts, ts)
	// Assembled from pieces so no credential-shaped literal crosses the write
	// path; the ledger stores the masked form, whose tail ties back to this key.
	liveKey := "sk-" + "livetest" + "-" + "7890"
	ledgerMask := "masked-" + "7890"
	exec(`INSERT INTO apiKeys (id, key, name, isActive, createdAt) VALUES ('key-1', ?, 'Reseller key', 1, ?)`, liveKey, ts)

	for i := 0; i < 6; i++ {
		clientKey := ""
		if i < 5 {
			clientKey = ledgerMask
		}
		exec(`INSERT INTO usageHistory (timestamp, provider, model, clientKey, promptTokens, completionTokens, cost, status, tokens)
			VALUES (?, 'openai', 'gpt-test', ?, 10, 20, 0.01, 'ok', '')`, ts, clientKey)
	}
	for i := 0; i < 2; i++ {
		exec(`INSERT INTO usageHistory (timestamp, provider, model, clientKey, promptTokens, completionTokens, cost, status, tokens)
			VALUES (?, 'anthropic', 'claude-test', '', 5, 5, 0.01, 'ok', '')`, ts)
	}
	// Latency observations: OpenAI is the reliable-fast winner (6 samples at
	// 100 ms), Mistral is faster but too thin (2 samples < 5), Anthropic slow.
	insertDetail := func(id, provider string, totalMs int) {
		data := fmt.Sprintf(`{"latency":{"ttft":10,"total":%d}}`, totalMs)
		exec(`INSERT INTO requestDetails (id, timestamp, provider, model, connectionId, status, data)
			VALUES (?, ?, ?, 'm', 'c', 'success', ?)`, id, ts, provider, data)
	}
	for i := 0; i < 6; i++ {
		insertDetail(fmt.Sprintf("rd-o%d", i), "openai", 100)
	}
	for i := 0; i < 7; i++ {
		insertDetail(fmt.Sprintf("rd-a%d", i), "anthropic", 300)
	}
	for i := 0; i < 2; i++ {
		insertDetail(fmt.Sprintf("rd-m%d", i), "mistral", 50)
	}
	return exec
}

// monitoringGet performs GET /api/monitoring and decodes the response,
// asserting the 200 and the no-store cache header every answer must carry.
// The raw body rides along for assertions on the exact bytes.
func monitoringGet(t *testing.T, router chi.Router) (map[string]any, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/monitoring", nil)
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/monitoring: status %d, body %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", got)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return payload, rec.Body.String()
}

// monitoringNum walks a dotted path of the decoded payload and returns the
// number found there (json/v2 decodes every number as float64 into any).
func monitoringNum(t *testing.T, payload map[string]any, path ...string) float64 {
	t.Helper()
	cur := any(payload)
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("path %v: %T is not an object", path, cur)
		}
		cur, ok = mm[p]
		if !ok {
			t.Fatalf("path %v: key %q missing (have %v)", path, p, keysOf(mm))
		}
	}
	n, ok := cur.(float64)
	if !ok {
		t.Fatalf("path %v: %v is not a number", path, cur)
	}
	return n
}

func monitoringStr(t *testing.T, payload map[string]any, path ...string) string {
	t.Helper()
	cur := any(payload)
	for _, p := range path {
		mm, ok := cur.(map[string]any)
		if !ok {
			t.Fatalf("path %v: %T is not an object", path, cur)
		}
		cur, ok = mm[p]
		if !ok {
			t.Fatalf("path %v: key %q missing (have %v)", path, p, keysOf(mm))
		}
	}
	s, ok := cur.(string)
	if !ok {
		t.Fatalf("path %v: %v is not a string", path, cur)
	}
	return s
}

func TestMonitoringSummary(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	exec := seedMonitoringFixture(t, repo)
	router := setupTestRouter(repo)

	body, rawBody := monitoringGet(t, router)

	if got := monitoringNum(t, body, "providers", "total"); got != 3 {
		t.Errorf("providers.total = %v, want 3", got)
	}
	if got := monitoringNum(t, body, "providers", "active"); got != 2 {
		t.Errorf("providers.active = %v, want 2", got)
	}
	if got := monitoringNum(t, body, "proxies", "pools"); got != 2 {
		t.Errorf("proxies.pools = %v, want 2", got)
	}
	if got := monitoringNum(t, body, "proxies", "activePools"); got != 1 {
		t.Errorf("proxies.activePools = %v, want 1", got)
	}
	if got := monitoringNum(t, body, "proxies", "totalProxies"); got != 3 {
		t.Errorf("proxies.totalProxies = %v, want 3", got)
	}
	if got := monitoringNum(t, body, "combos", "total"); got != 1 {
		t.Errorf("combos.total = %v, want 1", got)
	}
	if got := monitoringNum(t, body, "keys", "total"); got != 1 {
		t.Errorf("keys.total = %v, want 1", got)
	}

	// Fastest: OpenAI (6 samples at a 100 ms mean) beats the faster-but-thin
	// Mistral (2 samples) and the slow Anthropic.
	if got := monitoringStr(t, body, "fastest", "id"); got != "openai" {
		t.Errorf("fastest.id = %q, want openai", got)
	}
	if got := monitoringNum(t, body, "fastest", "meanMs"); got != 100 {
		t.Errorf("fastest.meanMs = %v, want 100", got)
	}
	if got := monitoringNum(t, body, "fastest", "samples"); got != 6 {
		t.Errorf("fastest.samples = %v, want 6", got)
	}
	if got := monitoringStr(t, body, "fastest", "name"); got == "" {
		t.Error("fastest.name is empty; the operator cannot read a bare id")
	}

	// Most used: OpenAI carried 6 of the window's 8 requests.
	if got := monitoringStr(t, body, "mostUsed", "id"); got != "openai" {
		t.Errorf("mostUsed.id = %q, want openai", got)
	}
	if got := monitoringNum(t, body, "mostUsed", "requests"); got != 6 {
		t.Errorf("mostUsed.requests = %v, want 6", got)
	}
	if got := monitoringNum(t, body, "mostUsed", "tokens"); got != 180 {
		t.Errorf("mostUsed.tokens = %v, want 180", got)
	}
	if got := monitoringNum(t, body, "mostUsed", "sharePct"); got != 75 {
		t.Errorf("mostUsed.sharePct = %v, want 75", got)
	}

	// Most used client key: named, never the raw secret; the no-key traffic
	// bucket is not a key and is excluded.
	if got := monitoringStr(t, body, "mostUsedKey", "name"); got != "Reseller key" {
		t.Errorf("mostUsedKey.name = %q, want Reseller key", got)
	}
	if got := monitoringNum(t, body, "mostUsedKey", "requests"); got != 5 {
		t.Errorf("mostUsedKey.requests = %v, want 5", got)
	}
	if got := monitoringNum(t, body, "mostUsedKey", "tokens"); got != 150 {
		t.Errorf("mostUsedKey.tokens = %v, want 150", got)
	}
	if got := monitoringNum(t, body, "mostUsedKey", "sharePct"); got != 63 {
		t.Errorf("mostUsedKey.sharePct = %v, want 63", got)
	}

	// Most keys: OpenAI holds 2 of the 3 connections, one live.
	if got := monitoringStr(t, body, "mostKeys", "id"); got != "openai" {
		t.Errorf("mostKeys.id = %q, want openai", got)
	}
	if got := monitoringNum(t, body, "mostKeys", "total"); got != 2 {
		t.Errorf("mostKeys.total = %v, want 2", got)
	}
	if got := monitoringNum(t, body, "mostKeys", "active"); got != 1 {
		t.Errorf("mostKeys.active = %v, want 1", got)
	}
	if got := monitoringNum(t, body, "mostKeys", "sharePct"); got != 67 {
		t.Errorf("mostKeys.sharePct = %v, want 67", got)
	}

	// providerNames carries the custom node's operator-chosen name.
	names, ok := body["providerNames"].(map[string]any)
	if !ok {
		t.Fatalf("providerNames missing or not an object: %v", body["providerNames"])
	}
	if got := names["openai-compatible-chat-abc"]; got != "My Node" {
		t.Errorf("providerNames[custom node] = %v, want My Node", got)
	}

	if got := monitoringStr(t, body, "health", "db"); got != "ok" {
		t.Errorf("health.db = %q, want ok", got)
	}
	if got := monitoringNum(t, body, "health", "breakersOpen"); got != 0 {
		t.Errorf("health.breakersOpen = %v, want 0", got)
	}

	// Host numbers are real on Linux; other ports render zeros rather than
	// inventing values.
	if system, ok := body["system"].(map[string]any); ok {
		if runtime.GOOS == "linux" {
			if got := system["cpuCores"].(float64); got < 1 {
				t.Errorf("system.cpuCores = %v, want >= 1", got)
			}
			if got := system["memTotalBytes"].(float64); got <= 0 {
				t.Errorf("system.memTotalBytes = %v, want > 0", got)
			}
			if got := system["memFreeBytes"].(float64); got <= 0 {
				t.Errorf("system.memFreeBytes = %v, want > 0 (MemAvailable, not free)", got)
			}
			if _, ok := system["disk"].(map[string]any); !ok {
				t.Errorf("system.disk missing; want the / filesystem block")
			}
			if got := system["uptimeSec"].(float64); got <= 0 {
				t.Errorf("system.uptimeSec = %v, want > 0", got)
			}
			if got := system["hostname"].(string); got == "" {
				t.Error("system.hostname is empty")
			}
			if !strings.Contains(system["os"].(string), "linux") {
				t.Errorf("system.os = %v, want it to name the platform", system["os"])
			}
		}
		if got, ok := system["appUptimeSec"].(float64); !ok || got < 0 {
			t.Errorf("system.appUptimeSec = %v, want >= 0", system["appUptimeSec"])
		}
		if _, ok := system["load"].([]any); !ok {
			t.Errorf("system.load missing or not a triple: %v", system["load"])
		}
	} else {
		t.Errorf("system missing or not an object: %v", body["system"])
	}

	// Names and numbers only: the raw key value must not appear anywhere.
	if strings.Contains(rawBody, "sk-livetest") {
		t.Error("response leaks a raw key value")
	}

	// A read inside the TTL is served from the snapshot: a row written after
	// the first read must not appear until the cache expires.
	exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		VALUES ('combo-2', 'Second', 'llm', '[]', ?, ?)`, time.Now().UTC().Format(time.RFC3339), time.Now().UTC().Format(time.RFC3339))
	cached, _ := monitoringGet(t, router)
	if got := monitoringNum(t, cached, "combos", "total"); got != 1 {
		t.Errorf("cached combos.total = %v, want 1 (served from the 5s snapshot)", got)
	}
}

func TestMonitoringCountsOpenBreakers(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	seedMonitoringFixture(t, repo)
	router := setupTestRouter(repo)

	// One pair held back by the per-model breaker (disabled counts as open:
	// it serves nothing until an operator resets it).
	parkModel(t, "openai", "bad-model")

	body, _ := monitoringGet(t, router)
	if got := monitoringNum(t, body, "health", "breakersOpen"); got != 1 {
		t.Errorf("health.breakersOpen = %v, want 1", got)
	}
}
