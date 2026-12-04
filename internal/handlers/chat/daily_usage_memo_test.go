package chat

import (
	"encoding/json"
	"testing"
	"time"
)

// TestDailyUsageMemoAnswersFromItsCache pins the memo: one read seats it and
// every later update inside the TTL merges into that cached map. The marker is
// the proof — a fresh parse would not have it.
func TestDailyUsageMemoAnswersFromItsCache(t *testing.T) {
	h := newProbeHandler(t)
	key := probeDailyKey(t)
	dropDailyUsageMemo()

	seedRow(t, h, key, 3)
	first := h.readDailyUsageForUpdate(key)
	first.memoMarker = true
	second := h.readDailyUsageForUpdate(key)
	if !second.memoMarker {
		t.Fatalf("the row was re-read on the second update: the marker set into the cached row is gone")
	}
	// The cache window is the documented trade: a row written behind the memo's
	// back is not visible until the TTL, exactly as the re-read test below pins.
	outside := map[string]any{"requests": 41.0}
	raw, err := json.Marshal(outside)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Repo.UpsertUsageDaily(key, string(raw)); err != nil {
		t.Fatal(err)
	}
	cached := h.readDailyUsageForUpdate(key)
	if got := cached.Requests; got != 3 {
		t.Fatalf("the memo re-read and served %d; inside the TTL it must answer from its own cached copy (3)", got)
	}
}

// TestDailyUsageMemoReReadsAfterTheTTL is the other half: the memo is a cache
// with an expiry, not a permanent shadow of the row.
func TestDailyUsageMemoReReadsAfterTheTTL(t *testing.T) {
	h := newProbeHandler(t)
	key := probeDailyKey(t)
	restore := dailyUsageMemoTTL
	dailyUsageMemoTTL = 5 * time.Millisecond
	t.Cleanup(func() { dailyUsageMemoTTL = restore })
	dropDailyUsageMemo()

	writeRow := func(requests float64) {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"requests": requests})
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Repo.UpsertUsageDaily(key, string(raw)); err != nil {
			t.Fatal(err)
		}
	}

	writeRow(7)
	if got := h.readDailyUsageForUpdate(key).Requests; got != 7 {
		t.Fatalf("the first read did not see the stored row: %v", got)
	}
	writeRow(9)
	time.Sleep(2 * dailyUsageMemoTTL)
	if got := h.readDailyUsageForUpdate(key).Requests; got != 9 {
		t.Fatalf("the memo answered a stale row after the TTL: %v", got)
	}
}

// TestDailyUsageUpdateStillAccumulatesIntoTheRow is the behaviour half: what the
// database ends up holding is what the uncached read-modify-write wrote, even
// with every update served from the memo inside one TTL window.
func TestDailyUsageUpdateStillAccumulatesIntoTheRow(t *testing.T) {
	h := newProbeHandler(t)
	restore := dailyUsageMemoTTL
	dailyUsageMemoTTL = time.Hour
	t.Cleanup(func() { dailyUsageMemoTTL = restore })
	dropDailyUsageMemo()

	for i := 0; i < 3; i++ {
		h.upsertDailyUsage("probe-provider", "gpt-probe", "/v1/chat/completions", "conn-1", "sk-****abcd", 100, 20, 5, 0.01)
		h.upsertDailyUsageError("probe-provider", "gpt-probe", "/v1/chat/completions", "conn-1", "sk-****abcd", "500")
	}

	stored, err := h.Repo.GetUsageDaily(time.Now().UTC().Format("2006-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	var row map[string]any
	if err := json.Unmarshal([]byte(stored), &row); err != nil {
		t.Fatalf("the stored row is not JSON: %v", err)
	}
	// Three successes and three error rows, all six counted as requests.
	wantRequests := 6.0
	if got := row["requests"]; got != wantRequests {
		t.Fatalf("stored requests = %v, want %v", got, wantRequests)
	}
	if got := row["totalRequests"]; got != wantRequests {
		t.Fatalf("stored totalRequests = %v, want %v", got, wantRequests)
	}
	if got := row["promptTokens"]; got != 300.0 {
		t.Fatalf("stored promptTokens = %v, want 300", got)
	}
	if got := row["completionTokens"]; got != 60.0 {
		t.Fatalf("stored completionTokens = %v, want 60", got)
	}
	if got := row["errors"]; got != 3.0 {
		t.Fatalf("stored errors = %v, want 3", got)
	}
	pp, ok := row["byProvider"].(map[string]any)
	if !ok {
		t.Fatalf("byProvider is %T, want an object", row["byProvider"])
	}
	entry, ok := pp["probe-provider"].(map[string]any)
	if !ok {
		t.Fatalf("byProvider.probe-provider is %T, want an object", pp["probe-provider"])
	}
	if got := entry["requests"]; got != wantRequests {
		t.Fatalf("byProvider.probe-provider.requests = %v, want %v", got, wantRequests)
	}
	if got := entry["errors"]; got != 3.0 {
		t.Fatalf("byProvider.probe-provider.errors = %v, want 3", got)
	}
}

// TestDailyUsageMemoDropForcesARead pins the primitive the failure path uses: a
// write the database refused calls this, and the next update must read the row
// again rather than merge onto a copy the database never accepted.
func TestDailyUsageMemoDropForcesARead(t *testing.T) {
	h := newProbeHandler(t)
	key := probeDailyKey(t)
	dropDailyUsageMemo()

	seedRow(t, h, key, 1)
	first := h.readDailyUsageForUpdate(key)
	first.memoMarker = true
	if !h.readDailyUsageForUpdate(key).memoMarker {
		t.Fatalf("the memo was not seated by the first read")
	}

	dropDailyUsageMemo()
	second := h.readDailyUsageForUpdate(key)
	if second.memoMarker {
		t.Fatalf("the memo answered after it was dropped")
	}
}

// TestGetJSONIntReadsWhatTheMemoWroteBack pins the bug the memo exposed: an
// increment writes an int into the map, and the next update inside the memo's
// window reads that int back. A reader that only accepted float64 — what a
// fresh parse always produces — froze every counter at its first increment.
func probeDailyKey(t *testing.T) string {
	t.Helper()
	return "2099-01-01"
}

// seedRow writes a row the memo can seat on: a missing day reads as an error and
// returns an empty map that is deliberately not memoized.
func seedRow(t *testing.T, h *ChatHandler, key string, requests float64) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"requests": requests})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Repo.UpsertUsageDaily(key, string(raw)); err != nil {
		t.Fatal(err)
	}
}
