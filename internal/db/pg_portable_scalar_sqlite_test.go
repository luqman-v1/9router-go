package db

import (
	"context"
	"path/filepath"
	"testing"

	"9router/proxy/internal/analyticsrange"
)

// portableUnboundedWindow is the whole-history window: every fixture row is
// inside it, so no timestamp floor decides the answer.
func portableUnboundedWindow() analyticsrange.Window { return analyticsrange.Window{} }

// newPortableSQLiteRepo opens a fresh SQLite database through the production
// open path and boots the shared core schema on it, so these regression tests
// run the real statements the gateway issues.
func newPortableSQLiteRepo(t *testing.T) *Repo {
	t.Helper()
	db, err := OpenDatabase(filepath.Join(t.TempDir(), "portable.sqlite"))
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := EnsureCoreSchema(db); err != nil {
		t.Fatalf("schema: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewRepo(db)
}

func seedPortableConnections(t *testing.T, r *Repo) {
	t.Helper()
	for _, row := range []struct {
		id, provider, name string
		active             int
	}{
		{"conn-1", "openai", "OpenAI Main", 1},
		{"conn-2", "openai", "openai backup", 0},
		{"conn-3", "anthropic", "Anthropic Prod", 1},
		{"conn-4", "gemini", "Gemini Only", 0},
		{"conn-5", "deepseek", "Mixed Case Node", 1},
	} {
		if _, err := r.db.Exec(
			`INSERT INTO providerConnections (id, provider, authType, name, email, priority, isActive, data, createdAt, updatedAt)
			 VALUES (?, ?, 'api_key', ?, '', 1, ?, '{}', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
			row.id, row.provider, row.name, row.active,
		); err != nil {
			t.Fatalf("seed connection %s: %v", row.id, err)
		}
	}
}

// Connection-name routing is case-insensitive on SQLite because of
// COLLATE NOCASE; the same predicate must hold on the portable form (#2049).
func TestResolveConnectionRoutingByPrefixCaseInsensitiveName(t *testing.T) {
	r := newPortableSQLiteRepo(t)
	seedPortableConnections(t, r)

	for _, prefix := range []string{"openai main", "OpenAI Main", "anthropic prod", "MIXED CASE NODE", "Mixed-Case-Node"} {
		provider, id, ok := r.ResolveConnectionRoutingByPrefix(prefix)
		if !ok {
			t.Errorf("ResolveConnectionRoutingByPrefix(%q) = not found, want a match", prefix)
			continue
		}
		if provider == "" || id == "" {
			t.Errorf("ResolveConnectionRoutingByPrefix(%q) = (%q, %q), want non-empty provider and id", prefix, provider, id)
		}
	}
	// The space/dash-normalized spelling still resolves through replace().
	if provider, id, ok := r.ResolveConnectionRoutingByPrefix("mixed-case-NODE"); !ok || provider != "deepseek" {
		t.Errorf("normalized name lookup = (%q, %q, %v), want (deepseek, _, true)", provider, id, ok)
	}
	// An inactive connection never routes.
	if _, _, ok := r.ResolveConnectionRoutingByPrefix("openai backup"); ok {
		t.Error("inactive connection routed by name")
	}
	// The primary-key lookup is unaffected.
	if provider, id, ok := r.ResolveConnectionRoutingByPrefix("conn-3"); !ok || provider != "anthropic" || id != "conn-3" {
		t.Errorf("by-id lookup = (%q, %q, %v), want (anthropic, conn-3, true)", provider, id, ok)
	}
}

// A provider whose every connection is switched off must read as inactive so
// the combo filter can gate it (#2050).
func TestProviderActiveStatusInactiveProviderOnly(t *testing.T) {
	r := newPortableSQLiteRepo(t)
	seedPortableConnections(t, r)

	status, err := r.ProviderActiveStatus(context.Background())
	if err != nil {
		t.Fatalf("ProviderActiveStatus: %v", err)
	}
	for provider, want := range map[string]bool{"openai": true, "anthropic": true, "gemini": false} {
		if status[provider] != want {
			t.Errorf("status[%s] = %v, want %v", provider, status[provider], want)
		}
	}
	if _, ok := status["nosuchprovider"]; ok {
		t.Error("a provider with no rows must be absent, not false")
	}
}

// The cache-hit KPI's two sums, on the fixture shape the issue reproduced:
// SQLite answers hit=40, total=100, and a cache-exclusive row stays out of both.
func TestGetUsageCacheHitTotalsSinceCacheHitRate(t *testing.T) {
	r := newPortableSQLiteRepo(t)
	for _, row := range []struct {
		promptTokens int
		tokens       string
	}{
		{100, `{"cached_tokens":40,"cache_creation_input_tokens":0}`},
		// A row whose whole input is the cache read (no prompt column, no
		// write) is a distorted import and stays out of both sums.
		{0, `{"cached_tokens":30,"prompt_tokens":30}`},
	} {
		if _, err := r.db.Exec(
			`INSERT INTO usageHistory (timestamp, provider, model, promptTokens, tokens)
			 VALUES ('2026-01-02T03:04:05Z', 'openai', 'gpt-4', ?, ?)`, row.promptTokens, row.tokens,
		); err != nil {
			t.Fatalf("seed %s: %v", row.tokens, err)
		}
	}
	hit, total, err := r.GetUsageCacheHitTotalsSince("2000-01-01T00:00:00Z")
	if err != nil {
		t.Fatalf("GetUsageCacheHitTotalsSince: %v", err)
	}
	if hit != 40 || total != 100 {
		t.Fatalf("cache hit totals = (%d, %d), want (40, 100)", hit, total)
	}
}

// The denominator is max(input, cached + writes) on both engines: on SQLite
// that is the scalar MAX(a, b), on PostgreSQL GREATEST (#2051).
func TestGetUsageCacheHitTotalsSinceDenominatorTakesLarger(t *testing.T) {
	r := newPortableSQLiteRepo(t)
	if _, err := r.db.Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, promptTokens, tokens)
		 VALUES ('2026-01-02T03:04:05Z', 'openai', 'gpt-4', 20, '{"cached_tokens":40,"cache_creation_input_tokens":5}')`,
	); err != nil {
		t.Fatalf("seed: %v", err)
	}
	hit, total, err := r.GetUsageCacheHitTotalsSince("2000-01-01T00:00:00Z")
	if err != nil {
		t.Fatalf("GetUsageCacheHitTotalsSince: %v", err)
	}
	if hit != 40 || total != 45 {
		t.Fatalf("cache hit totals = (%d, %d), want (40, 45) — cached+writes outruns the prompt column", hit, total)
	}
}

// Each cached-tokens shape the reader recognises, plus the junk shapes that
// PostgreSQL's strict integer cast rejects (#2056). The aggregations must not
// error on any of them. The reader groups by clientKey and every fixture row
// shares the empty one, so the expected total accumulates shape by shape.
func TestCachedTokensShapesCoerceWithoutError(t *testing.T) {
	r := newPortableSQLiteRepo(t)
	shapes := []struct {
		tokens string
		want   int
	}{
		{`{"cached_tokens":40}`, 40},
		{`{"cache_read_input_tokens":40}`, 80},
		{`{"prompt_tokens_details":{"cached_tokens":12}}`, 92},
		{`{"input_tokens_details":{"cached_tokens":7}}`, 99},
		{`{"prompt_eval_cached_count":9}`, 108},
		{`{"cached_tokens":true}`, 109},
		{`{"cached_tokens":"38abc"}`, 147},
		{`{"cached_tokens":"junk"}`, 147},
		{`not json at all`, 147},
	}
	for i, s := range shapes {
		if _, err := r.db.Exec(
			`INSERT INTO usageHistory (timestamp, provider, model, promptTokens, tokens, apiKey)
			 VALUES ('2026-01-02T03:04:05Z', 'openai', 'gpt-4', 100, ?, ?)`,
			s.tokens, "k"+string(rune('a'+i)),
		); err != nil {
			t.Fatalf("seed %s: %v", s.tokens, err)
		}
		rows, err := r.GetUsageGroupByClientKeySince("2000-01-01T00:00:00Z")
		if err != nil {
			t.Fatalf("GetUsageGroupByClientKeySince after %s: %v", s.tokens, err)
		}
		if len(rows) != 1 || rows[0].CachedTokens != s.want {
			t.Errorf("cached tokens for %s = %v, want %d", s.tokens, rows, s.want)
		}
	}
}

// The request-detail reads cast the same JSON scalars to integers: a boolean
// latency reads as the 1 SQLite's json_extract returns for it, and a
// non-numeric string contributes 0 rather than an error (#2056).
func TestRequestDetailsCoerceJSONScalarShapes(t *testing.T) {
	r := newPortableSQLiteRepo(t)
	if _, err := r.db.Exec(
		`INSERT INTO requestDetails (id, timestamp, provider, model, status, data)
		 VALUES ('rd-1', '2026-01-02T03:04:05Z', 'openai', 'gpt-4', 'success',
		         '{"latency":{"ttft":120,"total":800},"tokens":{"completion_tokens":40},"cost":0.5}')`,
	); err != nil {
		t.Fatalf("seed rd-1: %v", err)
	}
	if _, err := r.db.Exec(
		`INSERT INTO requestDetails (id, timestamp, provider, model, status, data)
		 VALUES ('rd-2', '2026-01-02T03:05:05Z', 'openai', 'gpt-4', 'success',
		         '{"latency":{"ttft":true,"total":"38abc"},"tokens":{"completion_tokens":"junk"},"cost":"bad"}')`,
	); err != nil {
		t.Fatalf("seed rd-2: %v", err)
	}
	page, total, err := r.GetRequestDetailsPaged(context.Background(), 50, 0, "")
	if err != nil {
		t.Fatalf("GetRequestDetailsPaged: %v", err)
	}
	if total != 2 || len(page) != 2 {
		t.Fatalf("page = (%d rows, %d total), want (2, 2)", len(page), total)
	}
	byID := map[string]int64{}
	for _, row := range page {
		byID[row.ID] = row.LatencyTotal
	}
	if byID["rd-1"] != 800 {
		t.Errorf("rd-1 latency total = %d, want 800", byID["rd-1"])
	}
	if byID["rd-2"] != 38 {
		t.Errorf("rd-2 latency total = %d, want 38 (leading numeric prefix coerced)", byID["rd-2"])
	}
	perf, err := r.GetRequestDetailPerf()
	if err != nil {
		t.Fatalf("GetRequestDetailPerf: %v", err)
	}
	if len(perf) != 2 {
		t.Fatalf("perf rows = %d, want 2", len(perf))
	}
	if _, err := r.GetModelTPSSince(context.Background(), ""); err != nil {
		t.Fatalf("GetModelTPSSince: %v", err)
	}
}

// The compression backfill reads saved-token counters written by older builds
// as booleans and non-numeric strings; both must read as numbers rather than
// fail the whole migration (#2056).
func TestBackfillCompressionAnalyticsCoercesJunkCounters(t *testing.T) {
	r := newPortableSQLiteRepo(t)
	if _, err := r.db.Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, promptTokens, tokens)
		 VALUES ('2026-01-02T03:04:05Z', 'openai', 'gpt-4', 100, '{"saved_tokens":40,"saved_percent":12.5,"original_input_tokens":100,"compressed_input_tokens":60}')`,
	); err != nil {
		t.Fatalf("seed clean row: %v", err)
	}
	if _, err := r.db.Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, promptTokens, tokens)
		 VALUES ('2026-01-02T03:05:05Z', 'openai', 'gpt-4', 50, '{"saved_tokens":true,"saved_percent":"junk","original_input_tokens":"80abc","compressed_input_tokens":10}')`,
	); err != nil {
		t.Fatalf("seed junk row: %v", err)
	}
	// EnsureCoreSchema already ran the backfill on the empty tables and marked
	// it done, so clear the mark to exercise the insert path this test seeds.
	if _, err := r.db.Exec(`DELETE FROM _meta WHERE key = 'migration_compression_backfill_done'`); err != nil {
		t.Fatalf("clear backfill mark: %v", err)
	}
	if err := BackfillCompressionAnalytics(context.Background(), r.db); err != nil {
		t.Fatalf("BackfillCompressionAnalytics: %v", err)
	}
	var saved int64
	if err := r.db.QueryRow(
		`SELECT COALESCE(SUM(actualTotalTokens), 0) FROM compressionAnalytics WHERE provider = 'openai'`,
	).Scan(&saved); err != nil {
		t.Fatalf("read backfill: %v", err)
	}
	if saved != 150 {
		t.Errorf("backfilled total tokens = %d, want 150 (100 + 50 prompt columns)", saved)
	}
}

// The backfill's top-savers list reports the source row id; the portable form
// casts the id to TEXT so a numeric id never fails a COALESCE against ”.
func TestCompressionAnalyticsSummaryTopSaversRequestID(t *testing.T) {
	r := newPortableSQLiteRepo(t)
	if _, err := r.db.Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, promptTokens, tokens)
		 VALUES ('2026-01-02T03:04:05Z', 'openai', 'gpt-4', 100, '{"saved_tokens":40,"saved_percent":12.5,"original_input_tokens":100,"compressed_input_tokens":60}')`,
	); err != nil {
		t.Fatalf("seed: %v", err)
	}
	summary, err := r.GetCompressionAnalyticsSummary(context.Background(), portableUnboundedWindow())
	if err != nil {
		t.Fatalf("GetCompressionAnalyticsSummary: %v", err)
	}
	if len(summary.TopSavers) != 1 {
		t.Fatalf("top savers = %d rows, want 1", len(summary.TopSavers))
	}
	if summary.TopSavers[0].RequestID == "" {
		t.Error("top saver request id is empty; the COALESCE against '' must keep the id")
	}
	if summary.TopSavers[0].TokensSaved != 40 {
		t.Errorf("top saver saved = %d, want 40", summary.TopSavers[0].TokensSaved)
	}
}
