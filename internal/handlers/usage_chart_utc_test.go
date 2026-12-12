package handlers

import (
	"testing"
	"time"
)

// RED proof for the daily-chart UTC key / local instant mismatch in
// dailyChartBuckets (internal/handlers/usage_chart.go). On base this fails:
// (1) the newest bucket carries a local-time label next to a UTC-keyed rollup
// row, and (2) the family-split range starts at now's time-of-day instead of
// UTC midnight, so rows earlier on the first day drop out of the family split
// while the rollup total still counts them.
func TestDailyChartBucketsUTCLabels(t *testing.T) {
	repo := setupChartTestDB(t)

	// now = 2026-06-02 01:30 in UTC+9 == 2026-06-01 16:30 UTC. The ledger keys
	// its daily rollup by UTC date, so "today" for the data is 2026-06-01 while
	// the local calendar date is 2026-06-02.
	loc := time.FixedZone("UTC+9", 9*3600)
	now := time.Date(2026, 6, 2, 1, 30, 0, 0, loc)
	wantKey := dayKeyFor(now) // "2026-06-01" — the newest bucket's UTC day

	if err := repo.UpsertUsageDaily(wantKey, `{"promptTokens":1000,"completionTokens":500,"cost":1.5}`); err != nil {
		t.Fatalf("seed daily: %v", err)
	}
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
		 VALUES (?, 'openai', 'gpt-5', 'conn-1', 'sk-1', '', '/v1/chat/completions', 100, 50, 1.5, 'ok', '{}', '{}')`,
		"2026-06-01T05:00:00Z",
	); err != nil {
		t.Fatalf("seed history: %v", err)
	}

	buckets := dailyChartBuckets(repo, now, 7)
	if len(buckets) != 7 {
		t.Fatalf("len(buckets) = %d, want 7", len(buckets))
	}
	last := buckets[len(buckets)-1]

	keyTime, err := time.Parse("2006-01-02", wantKey)
	if err != nil {
		t.Fatalf("parse key: %v", err)
	}
	wantLabel := keyTime.Format("Jan 2")
	if last.Label != wantLabel {
		t.Errorf("newest bucket label = %q, want %q — the label is local (%q) while the data is keyed by UTC day",
			last.Label, wantLabel, now.Format("Jan 2"))
	}
	if last.Tokens != 1500 {
		t.Errorf("newest bucket tokens = %d, want the seeded 1500 (UTC day %s rollup)", last.Tokens, wantKey)
	}
	if last.ByModel["gpt"] != 150 {
		t.Errorf("newest bucket gpt family = %d, want 150", last.ByModel["gpt"])
	}

	// First bucket: the oldest UTC day of the window is 2026-05-26 (six days
	// before the newest key at the same UTC time-of-day 16:30Z).
	firstKey := dayKeyFor(now.AddDate(0, 0, -6))
	if firstKey != "2026-05-26" {
		t.Fatalf("first bucket key = %q, want 2026-05-26", firstKey)
	}
	if err := repo.UpsertUsageDaily(firstKey, `{"promptTokens":1000,"completionTokens":500,"cost":1.5}`); err != nil {
		t.Fatalf("seed first daily: %v", err)
	}
	// A row at 05:00Z on that day: inside the window, before the range start
	// (16:30Z) the code derives from now's time-of-day.
	if _, err := repo.RawDB().Exec(
		`INSERT INTO usageHistory (timestamp, provider, model, connectionId, apiKey, clientKey, endpoint, promptTokens, completionTokens, cost, status, tokens, meta)
		 VALUES (?, 'openai', 'gpt-5', 'conn-1', 'sk-1', '', '/v1/chat/completions', 100, 50, 1.5, 'ok', '{}', '{}')`,
		firstKey+"T05:00:00Z",
	); err != nil {
		t.Fatalf("seed first history: %v", err)
	}

	buckets = dailyChartBuckets(repo, now, 7)
	first := buckets[0]
	if first.Tokens != 1500 {
		t.Errorf("first bucket tokens = %d, want the seeded 1500 (UTC day %s rollup)", first.Tokens, firstKey)
	}
	if first.ByModel["gpt"] != 150 {
		t.Errorf("first bucket gpt family = %d, want 150 — the family range starts at %s (now's time-of-day) instead of UTC midnight of %s",
			first.ByModel["gpt"], now.AddDate(0, 0, -6).UTC().Format(time.RFC3339), firstKey)
	}
}
