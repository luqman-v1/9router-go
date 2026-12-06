package chat

import (
	json "encoding/json/v2"
	"testing"
	"time"

	"9router/proxy/internal/db"
	"9router/proxy/internal/dbtest"
)

// snapshotDailyRow drives the daily aggregate the way the request path does —
// three successes and one failure, all through the same repo and day — and
// returns the stored row.
func snapshotDailyRow(t *testing.T) map[string]any {
	t.Helper()
	h := newDailyShapeHandler(t)
	restore := dailyUsageMemoTTL
	dailyUsageMemoTTL = 60 * 1000 * 1000 * 1000
	t.Cleanup(func() { dailyUsageMemoTTL = restore })
	dropDailyUsageMemo()
	t.Cleanup(dropDailyUsageMemo)

	for range 3 {
		h.upsertDailyUsage("probe-provider", "gpt-probe", "/v1/chat/completions", "conn-1", "sk-****abcd", 100, 20, 5, 0.01)
	}
	h.upsertDailyUsageError("probe-provider", "gpt-probe", "/v1/chat/completions", "conn-1", "sk-****abcd", "500")

	raw, err := h.Repo.GetUsageDaily(dailyKeyNow(t))
	if err != nil {
		t.Fatalf("read the stored daily row: %v", err)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatalf("the stored row is not JSON: %v", err)
	}
	return row
}

func dailyKeyNow(t *testing.T) string {
	t.Helper()
	return dailyKeyForTest()
}

// newDailyShapeHandler builds a handler on a real SQLite file, the way the
// production path writes.
func newDailyShapeHandler(t *testing.T) *ChatHandler {
	t.Helper()
	path := t.TempDir() + "/daily.db"
	sqlDB, err := db.OpenDatabase(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := dbtest.CreateTables(sqlDB); err != nil {
		t.Fatalf("tables: %v", err)
	}
	return &ChatHandler{Repo: db.NewRepo(sqlDB)}
}

// TestDailyUsageRowKeepsTheStoredShape is the pin the typed-row work must not
// break: every member the dashboard reads, with the value it has after four
// requests through one connection. Member ORDER is not part of the contract —
// the dashboard reads by name, and json/v2 sorts map members either way — so
// this asserts the parsed shape, which is what a reader sees.
func TestDailyUsageRowKeepsTheStoredShape(t *testing.T) {
	row := snapshotDailyRow(t)

	// Captured from the implementation this pins, not from what it "should" be:
	//   - the error path adds no cost, so cost is 3 x 0.01, not 4 x 0.01;
	//   - the error path writes only byProvider and byModel (both carrying
	//     "errors"), so byEndpoint/byApiKey/byAccount/providers stay at the three
	//     successful requests;
	//   - maskAPIKey masks the middle of a key, so the byApiKey bucket is keyed
	//     by the masked value.
	masked := maskAPIKey("sk-****abcd")
	want := map[string]any{
		"requests": 4.0, "promptTokens": 300.0, "completionTokens": 60.0,
		"cachedTokens": 15.0, "cost": 0.03,
		"totalPromptTokens": 300.0, "totalCompletionTokens": 60.0,
		"totalRequests": 4.0, "errors": 1.0,

		"byProvider": map[string]any{
			"probe-provider": map[string]any{
				"requests": 4.0, "promptTokens": 300.0, "completionTokens": 60.0,
				"cachedTokens": 15.0, "cost": 0.03, "errors": 1.0,
			},
		},
		"byModel": map[string]any{
			"gpt-probe|probe-provider": map[string]any{
				"requests": 4.0, "promptTokens": 300.0, "completionTokens": 60.0,
				"cachedTokens": 15.0, "cost": 0.03, "errors": 1.0,
				"rawModel": "gpt-probe", "provider": "probe-provider",
			},
		},
		"byApiKey": map[string]any{
			masked + "|gpt-probe|probe-provider": map[string]any{
				"requests": 3.0, "promptTokens": 300.0, "completionTokens": 60.0,
				"cachedTokens": 15.0, "cost": 0.03,
				"rawModel": "gpt-probe", "provider": "probe-provider", "apiKey": masked,
			},
		},
		"byEndpoint": map[string]any{
			"/v1/chat/completions|gpt-probe|probe-provider": map[string]any{
				"requests": 3.0, "promptTokens": 300.0, "completionTokens": 60.0,
				"cachedTokens": 15.0, "cost": 0.03,
				"endpoint": "/v1/chat/completions", "rawModel": "gpt-probe", "provider": "probe-provider",
			},
		},
		"byAccount": map[string]any{
			"conn-1": map[string]any{
				"requests": 3.0, "promptTokens": 300.0, "completionTokens": 60.0,
				"cachedTokens": 15.0, "cost": 0.03,
				"rawModel": "gpt-probe", "provider": "probe-provider",
			},
		},
		"providers": map[string]any{
			"probe-provider": map[string]any{
				"promptTokens": 300.0, "completionTokens": 60.0, "requests": 3.0,
				"models": map[string]any{
					"gpt-probe": map[string]any{
						"promptTokens": 300.0, "completionTokens": 60.0, "requests": 3.0,
					},
				},
			},
		},
	}

	for key, wantValue := range want {
		gotValue, ok := row[key]
		if !ok {
			t.Errorf("the stored row lost %q", key)
			continue
		}
		if !equalJSON(gotValue, wantValue) {
			t.Errorf("%q = %#v, want %#v", key, gotValue, wantValue)
		}
	}
	// And nothing extra appeared: an unknown member would mean a shape change
	// the dashboard might not expect.
	for key := range row {
		if _, ok := want[key]; !ok {
			t.Errorf("the stored row grew an unexpected member %q = %#v", key, row[key])
		}
	}
}

// equalJSON compares two decoded JSON values. Both sides are marshaled with
// Deterministic(true) because json/v2's plain Marshal emits map members in Go's
// iteration order, which is randomized: two maps with identical content can
// serialize to different bytes, and comparing those bytes would report a
// difference that is not there. (This helper was wrong on the first attempt and
// the golden capture was right — worth knowing before anyone trusts it again.)
func equalJSON(a, b any) bool {
	ab, err1 := json.Marshal(a, json.Deterministic(true))
	bb, err2 := json.Marshal(b, json.Deterministic(true))
	if err1 != nil || err2 != nil {
		return false
	}
	return string(ab) == string(bb)
}

// TestDailyUsageRowColdStartStartsEmpty pins the other half: a day with no row
// yet. The first request must produce exactly one request's worth of every
// counter, with the conditional members filled, and no stray zeros.
func TestDailyUsageRowColdStartStartsEmpty(t *testing.T) {
	h := newDailyShapeHandler(t)
	dropDailyUsageMemo()
	t.Cleanup(dropDailyUsageMemo)

	h.upsertDailyUsage("p", "m", "/ep", "c", "sk-****wxyz", 7, 3, 1, 0.005)

	raw, err := h.Repo.GetUsageDaily(dailyKeyNow(t))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if row["requests"] != 1.0 {
		t.Errorf("requests = %v, want 1", row["requests"])
	}
	if row["promptTokens"] != 7.0 || row["completionTokens"] != 3.0 || row["cachedTokens"] != 1.0 {
		t.Errorf("token counters wrong: %#v", row)
	}
	// "errors" belongs to the error path only; a success-only day must not have it.
	if _, ok := row["errors"]; ok {
		t.Errorf("a success-only day carries errors: %#v", row["errors"])
	}
}

// TestDailyUsageRowSurvivesAReparse pins the memo's round-trip: a row written,
// read back from the database, and merged again must accumulate rather than
// reset. This is the failure a typed row would hit if a field went missing.
func TestDailyUsageRowSurvivesAReparse(t *testing.T) {
	h := newProbeHandler(t)
	dropDailyUsageMemo()
	t.Cleanup(dropDailyUsageMemo)

	h.upsertDailyUsage("p", "m", "/ep", "c", "sk-****wxyz", 7, 3, 1, 0.005)
	dropDailyUsageMemo() // force the next read to hit the database
	h.upsertDailyUsage("p", "m", "/ep", "c", "sk-****wxyz", 7, 3, 1, 0.005)

	raw, err := h.Repo.GetUsageDaily(dailyKeyNow(t))
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(raw), &row); err != nil {
		t.Fatalf("not JSON: %v", err)
	}
	if row["requests"] != 2.0 || row["promptTokens"] != 14.0 {
		t.Fatalf("a reparse did not accumulate: %#v", row)
	}
	pp := row["providers"].(map[string]any)["p"].(map[string]any)
	if pp["requests"] != 2.0 || pp["promptTokens"] != 14.0 {
		t.Fatalf("the legacy providers block did not accumulate: %#v", pp)
	}
}

func dailyKeyForTest() string {
	return time.Now().UTC().Format("2006-01-02")
}
