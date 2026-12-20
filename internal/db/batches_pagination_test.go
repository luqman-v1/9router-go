package db

import (
	"context"
	"testing"
)

// TestListBatchesPaginationWalksEveryPage is the #2809 regression: the cursor
// is the last id of the previous page under ORDER BY created_at DESC, so the
// next page must hold the *older* rows. `id > ?` returned only rows the first
// page had already served, and a client walking pages looped forever.
func TestListBatchesPaginationWalksEveryPage(t *testing.T) {
	r := openEphemeralSchemaDB(t)
	ctx := context.Background()

	var ids []string
	for range 5 {
		b, err := r.CreateBatch(ctx, "file-1", "/v1/chat/completions", "24h", nil)
		if err != nil {
			t.Fatalf("CreateBatch: %v", err)
		}
		ids = append(ids, b.ID)
	}

	// created_at has second precision, so the five inserts can tie; the id
	// DESC tiebreak must make the walk deterministic either way. Newest
	// first, so page 1 is the last two created batches.
	want := []string{ids[4], ids[3], ids[2], ids[1], ids[0]}

	seen := 0
	after := ""
	for page := 0; page < 3; page++ {
		batch, err := r.ListBatches(ctx, BatchFilter{Limit: 2, After: after})
		if err != nil {
			t.Fatalf("page %d: %v", page, err)
		}
		for _, b := range batch {
			if seen >= len(want) {
				t.Fatalf("walk returned more than %d batches", len(want))
			}
			if b.ID != want[seen] {
				t.Fatalf("walk position %d = %s, want %s (newest-first, no repeats)", seen, b.ID, want[seen])
			}
			seen++
		}
		if len(batch) < 2 {
			break
		}
		after = batch[len(batch)-1].ID
	}
	if seen != len(want) {
		t.Fatalf("walk saw %d batches, want all %d exactly once", seen, len(want))
	}
}
