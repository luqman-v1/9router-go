package semanticcache

import (
	"context"
	"testing"
	"time"
)

// The invalidation prefix is an operator-supplied literal, not a LIKE pattern:
// `ab_` must not delete keys such as `abc1` just because `_` matches any
// character in SQL.
func TestPersistentLRUStore_InvalidateByPrefixTreatsWildcardsLiterally(t *testing.T) {
	db, cleanup := setupTestSQLite(t)
	defer cleanup()

	ctx := context.Background()
	store := NewPersistentStore(db, 10, time.Hour)
	defer store.Close()

	entry := Entry{
		Key:          "abc1",
		Model:        "gpt-4o",
		ResponseBody: []byte(`{}`),
		ContentType:  "application/json",
		StoredAt:     time.Now(),
	}
	if err := store.Put(ctx, entry.Key, entry); err != nil {
		t.Fatalf("put: %v", err)
	}
	if got := store.DBLen(); got != 1 {
		t.Fatalf("DBLen() = %d, want 1", got)
	}

	if got := store.InvalidateByModelAndPrefix(ctx, "", "ab_"); got != 0 {
		t.Fatalf("invalidated = %d, want 0 (no key starts with the literal prefix)", got)
	}
	if got := store.DBLen(); got != 1 {
		t.Errorf("DBLen() = %d, want 1: the wildcard prefix over-deleted a cache row", got)
	}
}
