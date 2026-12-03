package db

import (
	"context"
	json "encoding/json/v2"
	"testing"
)

// TestSettingsSharedForRequestHandsOutOneValue pins the shared read path: within
// one request every reader gets the same memoized value, and the exported path
// still hands out a private copy per caller. The nine request-path helpers used
// to each pay a full deep clone of the settings row for the privilege of
// reading one field.
func TestSettingsSharedForRequestHandsOutOneValue(t *testing.T) {
	r := openSharedReaderTestRepo(t)
	rowBlob, err := json.Marshal(DefaultSettings())
	if err != nil {
		t.Fatalf("marshal defaults: %v", err)
	}
	if _, err := r.db.Exec(`INSERT INTO settings (id, data) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data`, string(rowBlob)); err != nil {
		t.Fatalf("seed settings row: %v", err)
	}

	ctx := WithRequestSettings(context.Background())
	first := r.SettingsSharedForRequest(ctx)
	second := r.SettingsSharedForRequest(ctx)
	if first == nil || second == nil {
		t.Fatalf("shared read returned nil: %v %v", first, second)
	}
	if first != second {
		t.Fatalf("two reads inside one request returned different values (%p, %p): the row is re-parsed or re-cloned per caller", first, second)
	}

	// The exported path still clones: a caller that mutates must not change
	// what the next reader in the same request sees.
	a := r.SettingsForRequest(ctx)
	b := r.SettingsForRequest(ctx)
	if a == b {
		t.Errorf("SettingsForRequest handed out the same pointer twice: a mutating caller would corrupt the memo")
	}
	a.SeatAttemptBudgetMs = 12345
	if b.SeatAttemptBudgetMs == 12345 {
		t.Errorf("a write into one caller's clone was visible in another's")
	}
	if r.SettingsSharedForRequest(ctx).SeatAttemptBudgetMs == 12345 {
		t.Errorf("a write into the exported clone leaked into the shared value")
	}
}

// TestSettingsSharedForRequestIsFreshPerRequest pins the freshness half: the
// shared value is per-request, so a dashboard write between two requests is
// visible to the next one, and the value an in-flight request already holds is
// never mutated under it.
func TestSettingsSharedForRequestIsFreshPerRequest(t *testing.T) {
	r := openSharedReaderTestRepo(t)
	seed := `{"seatAttemptBudgetMs":10,"observabilityMode":"full"}`
	if _, err := r.db.Exec(`INSERT INTO settings (id, data) VALUES (1, ?)
		ON CONFLICT(id) DO UPDATE SET data = excluded.data`, seed); err != nil {
		t.Fatalf("seed settings row: %v", err)
	}

	inflight := WithRequestSettings(context.Background())
	before := r.SettingsSharedForRequest(inflight)
	if before.SeatAttemptBudgetMs != 10 {
		t.Fatalf("first read seatAttemptBudgetMs = %d, want 10", before.SeatAttemptBudgetMs)
	}

	if _, err := r.db.Exec(`UPDATE settings SET data = ? WHERE id = 1`,
		`{"seatAttemptBudgetMs":99}`); err != nil {
		t.Fatalf("update row: %v", err)
	}

	if before.SeatAttemptBudgetMs != 10 {
		t.Fatalf("the write changed the value an in-flight request already held: %d", before.SeatAttemptBudgetMs)
	}
	next := WithRequestSettings(context.Background())
	after := r.SettingsSharedForRequest(next)
	if after.SeatAttemptBudgetMs != 99 {
		t.Fatalf("next request seatAttemptBudgetMs = %d, want 99 (a stale cache)", after.SeatAttemptBudgetMs)
	}
}

// openSharedReaderTestRepo opens the house test database with a settings table.
func openSharedReaderTestRepo(t *testing.T) *Repo {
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
