package chat

import (
	"testing"
	"time"
)

// TestDailyUsageMemoIsScopedToOneRepository is the regression test for a real
// CI failure: the memo was keyed on the date alone, so a process holding two
// databases — every integration test's fresh file, a tenant swap, a reopen after
// a restore — inherited the first one's totals for that day. The failing run was
// TestUsageStatsAggregatesCompletedRequests reporting totalRequests = 4 for a
// test that served 2, because the memo still held the previous test's rows.
func TestDailyUsageMemoIsScopedToOneRepository(t *testing.T) {
	restore := dailyUsageMemoTTL
	dailyUsageMemoTTL = time.Hour
	t.Cleanup(func() { dailyUsageMemoTTL = restore })
	dropDailyUsageMemo()
	t.Cleanup(dropDailyUsageMemo)

	// Two handlers on two separate databases, the same day.
	first := newProbeHandler(t)
	second := newProbeHandler(t)
	// The upserts write the date they run on, so the reads must ask for that
	// same key — not the 2099 probe key the memo tests use.
	today := time.Now().UTC().Format("2006-01-02")

	// The first writes its day's totals.
	first.upsertDailyUsage("probe-provider", "gpt-probe", "/v1/chat/completions", "conn-1", "sk-****abcd", 100, 20, 5, 0.01)

	// The second must read its own row, not the memo the first one seated:
	// its database is empty, so the merge starts from zero.
	row := second.readDailyUsageForUpdate(today)
	if got := getJSONInt(row, "requests"); got != 0 {
		t.Fatalf("the second repository's row was answered from the first's memo: requests=%d, want 0 (its own database is empty)", got)
	}

	// And the first repository still answers from its memo.
	again := first.readDailyUsageForUpdate(today)
	if got := getJSONInt(again, "requests"); got != 1 {
		t.Fatalf("the first repository lost its memo: requests=%d, want 1", got)
	}

	// A write through the second repository re-seats the memo for that repo,
	// and must not reach back into the first one's totals.
	second.upsertDailyUsage("probe-provider", "gpt-probe", "/v1/chat/completions", "conn-1", "sk-****abcd", 5, 1, 0, 0.001)
	secondRow := second.readDailyUsageForUpdate(today)
	if got := getJSONInt(secondRow, "requests"); got != 1 {
		t.Fatalf("the second repository accumulated the first's row: requests=%d, want 1", got)
	}
	if got := getJSONInt(secondRow, "promptTokens"); got != 5 {
		t.Fatalf("the second repository's promptTokens = %d, want 5 — the first repository's 100 leaked", got)
	}
}
