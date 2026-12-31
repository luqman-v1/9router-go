package db

import (
	"testing"
	"time"
)

func TestJailbreakUsageBatchesFlushesAndMergesAcrossRepos(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	countRows := func() int {
		t.Helper()
		var n int
		if err := database.QueryRow(
			`SELECT COUNT(*) FROM kv WHERE scope = ? AND key LIKE ?`,
			jailbreakScope, jailbreakUsagePrefix+"%",
		).Scan(&n); err != nil {
			t.Fatalf("count usage rows: %v", err)
		}
		return n
	}

	if err := repo.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("record deepseek: %v", err)
	}
	if err := repo.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("record deepseek again: %v", err)
	}
	if err := repo.RecordJailbreakUsage("soul"); err != nil {
		t.Fatalf("record soul: %v", err)
	}
	if got := countRows(); got != 0 {
		t.Fatalf("pending usage was flushed immediately: %d rows", got)
	}
	usage, err := repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("read pending usage: %v", err)
	}
	if usage["deepseek"] != 2 || usage["soul"] != 1 {
		t.Fatalf("pending usage = %+v, want deepseek=2 soul=1", usage)
	}

	repo.FlushJailbreakUsage("deepseek")
	if got := countRows(); got != 1 {
		t.Fatalf("after flushing deepseek: %d rows, want 1", got)
	}
	usage, err = repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("usage after single flush: %v", err)
	}
	if usage["deepseek"] != 2 || usage["soul"] != 1 {
		t.Fatalf("usage after single flush = %+v, want deepseek=2 soul=1", usage)
	}

	// A record after the interval elapses flushes its own pending delta
	// automatically, resetting the count without double-writing it.
	repo.jbUsageMu.Lock()
	repo.jbUsage["soul"].lastFlush = time.Now().Add(-2 * jailbreakUsageFlushInterval)
	repo.jbUsageMu.Unlock()
	if err := repo.RecordJailbreakUsage("soul"); err != nil {
		t.Fatalf("record soul after interval: %v", err)
	}
	if got := countRows(); got != 2 {
		t.Fatalf("after auto flush: %d rows, want 2", got)
	}
	var raw string
	if err := database.QueryRow(
		`SELECT value FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, jailbreakUsagePrefix+"soul",
	).Scan(&raw); err != nil {
		t.Fatalf("read stored soul usage: %v", err)
	}
	if raw != "2" {
		t.Fatalf("stored soul usage = %q, want 2", raw)
	}

	// Two Repo instances flushing the same preset must add in SQL, not
	// overwrite one another's totals.
	other := NewRepo(database)
	if err := other.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("other record 1: %v", err)
	}
	if err := other.RecordJailbreakUsage("deepseek"); err != nil {
		t.Fatalf("other record 2: %v", err)
	}
	other.FlushAllJailbreakUsage()
	if err := database.QueryRow(
		`SELECT value FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, jailbreakUsagePrefix+"deepseek",
	).Scan(&raw); err != nil {
		t.Fatalf("read stored deepseek usage: %v", err)
	}
	if raw != "4" {
		t.Fatalf("stored deepseek usage = %q, want 4 after additive flush", raw)
	}
	usage, err = repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("final usage: %v", err)
	}
	if usage["deepseek"] != 4 || usage["soul"] != 2 {
		t.Fatalf("final usage = %+v, want deepseek=4 soul=2", usage)
	}
}

func TestRecordJailbreakUsageDefersDatabaseWrite(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	if err := repo.RecordJailbreakUsage("deferred"); err != nil {
		t.Fatalf("record usage: %v", err)
	}
	var stored int
	if err := database.QueryRow(
		`SELECT COUNT(*) FROM kv WHERE scope = ? AND key = ?`,
		jailbreakScope, jailbreakUsagePrefix+"deferred",
	).Scan(&stored); err != nil {
		t.Fatalf("count stored rows: %v", err)
	}
	if stored != 0 {
		t.Fatalf("usage was written synchronously: %d rows, want 0 pending", stored)
	}
	usage, err := repo.JailbreakUsage()
	if err != nil {
		t.Fatalf("read usage: %v", err)
	}
	if usage["deferred"] != 1 {
		t.Fatalf("usage = %+v, want deferred=1", usage)
	}
}
