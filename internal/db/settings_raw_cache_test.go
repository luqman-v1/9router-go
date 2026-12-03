package db

import (
	"context"
	"encoding/json/v2"
	"runtime"
	"testing"
)

// seedSettingsRow writes a settings row the request path can read. The shape is
// the same blob the dashboard writes; the values are the ones the three
// request-path helpers read (rate-limit defaults, the guardrails kill-switch,
// and a provider's header overrides).
func seedSettingsRow(t *testing.T, r *Repo, extra string) {
	t.Helper()
	blob := `{"guardrailsEnabled":false,"rateLimitEnabled":true,"defaultRpm":42,` +
		`"defaultTpm":7000,"rateWindowSeconds":30,"providerOverrides":{"p":` +
		`{"headers":{"x-test":"1"}}}}`
	if extra != "" {
		blob = blob[:len(blob)-1] + "," + extra + "}"
	}
	if _, err := r.db.Exec(`INSERT INTO settings (id, data) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data`, blob); err != nil {
		t.Fatalf("seed settings row: %v", err)
	}
}

// openSettingsRawTestRepo opens the house test database with a settings table.
func openSettingsRawTestRepo(t *testing.T) *Repo {
	t.Helper()
	database, cleanup := setupTestDB(t)
	t.Cleanup(cleanup)
	if _, err := database.Exec(`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY,
		data TEXT NOT NULL
	);`); err != nil {
		t.Fatalf("create settings table: %v", err)
	}
	return NewRepo(database)
}

// allocBytesPerCall reports the bytes one call allocates in the steady state:
// the warm-up runs are discarded and a GC is forced before the measurement
// window so nothing already-garbage is counted.
func allocBytesPerCall(t *testing.T, warmup, runs int, fn func()) float64 {
	t.Helper()
	for range warmup {
		fn()
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		fn()
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// TestSettingsRawSharedIsContentCached pins the cache the request-path raw
// readers run through: the row's parse is keyed on the row's raw string, so a
// caller pays one unmarshal per distinct row content rather than one per
// request. Each call goes through its own request context, which is what a real
// request looks like — the per-request holder memo cannot help across requests.
//
// The reference is one unmarshal of the same blob on this machine, so the
// assertion is "the request path costs a fraction of parsing the row", not a
// magic byte count. The row read itself is not free and is deliberately kept:
// the answer must never be stale across requests.
//
// The seeded row is the real defaults blob, so the parse the readers used to pay
// is the one a production install pays.
func TestSettingsRawSharedIsContentCached(t *testing.T) {
	r := openSettingsRawTestRepo(t)
	rowBlob, err := json.Marshal(DefaultSettings())
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	if _, err := r.db.Exec(`INSERT INTO settings (id, data) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data`, string(rowBlob)); err != nil {
		t.Fatalf("seed settings row: %v", err)
	}

	unmarshalCost := allocBytesPerCall(t, 20, 200, func() {
		var m map[string]any
		_ = json.Unmarshal(rowBlob, &m)
	})
	// The floor of any cached reader is the row read itself, which is
	// deliberately kept: the answer must never be stale across requests.
	rowReadCost := allocBytesPerCall(t, 20, 200, func() {
		ctx := WithRequestSettings(context.Background())
		holder, _ := ctx.Value(requestSettingsKey{}).(*requestSettingsHolder)
		holder.mu.Lock()
		r.loadRawStrLocked(holder)
		holder.mu.Unlock()
	})
	// The measured call is one of the request-path readers the fix reroutes:
	// RateLimitDefaultsForRequest reads one key off the row.
	readerCost := allocBytesPerCall(t, 20, 200, func() {
		ctx := WithRequestSettings(context.Background())
		_ = r.RateLimitDefaultsForRequest(ctx)
	})

	// The reader must cost the row read and little else. One unmarshal of the
	// row (measured above) is what the reader used to pay on top of it, and a
	// copy of the whole map after that.
	if readerCost > rowReadCost*3/2 {
		t.Fatalf("RateLimitDefaultsForRequest allocated %.0f bytes per call, want no more than the row read (%.0f bytes) plus a little — one unmarshal of the row is %.0f bytes, so the parse still runs per request", readerCost, rowReadCost, unmarshalCost)
	}
}

// TestSettingsRawCacheInvalidatesOnNewContent is the safety half: the cache is
// keyed on content, so a dashboard write between two requests is never served
// stale.
func TestSettingsRawCacheInvalidatesOnNewContent(t *testing.T) {
	r := openSettingsRawTestRepo(t)
	seedSettingsRow(t, r, "")

	ctx := WithRequestSettings(context.Background())
	raw, err := r.SettingsRawForRequest(ctx)
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if v, ok := raw["guardrailsEnabled"].(bool); !ok || v {
		t.Fatalf("first read guardrailsEnabled = %v, want false", raw["guardrailsEnabled"])
	}

	if _, err := r.db.Exec(`UPDATE settings SET data = ? WHERE id = 1`,
		`{"guardrailsEnabled":true,"defaultRpm":43}`); err != nil {
		t.Fatalf("update row: %v", err)
	}

	fresh := WithRequestSettings(context.Background())
	after, err := r.SettingsRawForRequest(fresh)
	if err != nil {
		t.Fatalf("read after update: %v", err)
	}
	if v, ok := after["guardrailsEnabled"].(bool); !ok || !v {
		t.Fatalf("after the write guardrailsEnabled = %v, want true (a stale cache)", after["guardrailsEnabled"])
	}
	if after["defaultRpm"] == nil {
		t.Fatalf("after the write the row lost defaultRpm: %v", after)
	}
}

// TestSettingsWritersDoNotMutateTheSharedRawParse pins the other callers of the
// cached parse. The CI race detector caught the settings write path merging into
// the map GetSettingsRaw handed back once that map became the shared cached
// parse; this makes it a deterministic test. A map captured before a write must
// keep its old value, and the next read must see the new one.
func TestSettingsWritersDoNotMutateTheSharedRawParse(t *testing.T) {
	r := openSettingsRawTestRepo(t)
	seedSettingsRow(t, r, "")

	before, err := r.settingsRawShared(WithRequestSettings(context.Background()))
	if err != nil {
		t.Fatalf("first read: %v", err)
	}
	if got := settingsInt(before["defaultRpm"]); got != 42 {
		t.Fatalf("first read defaultRpm = %v, want 42", before["defaultRpm"])
	}

	if err := r.UpdateSettingsRaw(map[string]any{"defaultRpm": 99}); err != nil {
		t.Fatalf("UpdateSettingsRaw: %v", err)
	}

	if got := settingsInt(before["defaultRpm"]); got != 42 {
		t.Fatalf("the write mutated the shared parse a reader already held: defaultRpm is now %v", before["defaultRpm"])
	}

	after, err := r.settingsRawShared(WithRequestSettings(context.Background()))
	if err != nil {
		t.Fatalf("read after write: %v", err)
	}
	if got := settingsInt(after["defaultRpm"]); got != 99 {
		t.Fatalf("after the write defaultRpm = %v, want 99 (a stale cache)", after["defaultRpm"])
	}
}

// TestRequestPathReadersShareTheRawParse pins the other half of the change:
// the three request-path helpers read the same memoized parse, and the exported
// writer path still gets a map it may mutate without touching the memo.
func TestRequestPathReadersShareTheRawParse(t *testing.T) {
	r := openSettingsRawTestRepo(t)
	seedSettingsRow(t, r, "")

	ctx := WithRequestSettings(context.Background())
	defaults := r.RateLimitDefaultsForRequest(ctx)
	if defaults.RPM != 42 || defaults.WindowSeconds != 30 || !defaults.Enabled {
		t.Fatalf("rate-limit defaults read wrong values: %+v", defaults)
	}
	if r.GuardrailsEnabledForRequest(ctx) {
		t.Errorf("guardrailsEnabled should read false from the shared parse")
	}
	ov, err := r.GetProviderOverrideForRequest(ctx, "p")
	if err != nil {
		t.Fatalf("provider override: %v", err)
	}
	if ov == nil || ov.Headers["x-test"] != "1" {
		t.Fatalf("provider override read wrong values: %+v", ov)
	}

	// The exported path hands out a copy: a caller writing into it must not
	// change what the next reader in the same request sees.
	copyForWriter, err := r.SettingsRawForRequest(ctx)
	if err != nil {
		t.Fatalf("SettingsRawForRequest: %v", err)
	}
	copyForWriter["guardrailsEnabled"] = true
	if r.GuardrailsEnabledForRequest(ctx) {
		t.Errorf("a write into the caller's copy leaked into the request memo")
	}
}
