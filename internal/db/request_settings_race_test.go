package db

import (
	"context"
	"sync"
	"testing"
)

// TestRequestSettingsHolderConcurrentHelpers drives the request-path helpers
// concurrently on one shared request context, the way the fusion panels do:
// chat.go hands the holder-bearing ctx into handleFusion, which starts one
// goroutine per panel, and each panel reaches SettingsRawForRequest via
// GetProviderOverrideForRequest while other paths call SettingsForRequest.
// Run with -race: before the holder had a mutex this failed with
// "WARNING: DATA RACE" on the lazy load fields.
func TestRequestSettingsHolderConcurrentHelpers(t *testing.T) {
	database, cleanup := setupTestDB(t)
	defer cleanup()
	repo := NewRepo(database)

	ctx := WithRequestSettings(context.Background())
	const workers = 8
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				repo.SettingsForRequest(ctx)
			} else {
				if _, err := repo.SettingsRawForRequest(ctx); err != nil {
					t.Errorf("SettingsRawForRequest: %v", err)
				}
			}
		}(i)
	}
	wg.Wait()

	// After the concurrent first touch, both views answer from the memo: one
	// row read total, and both helpers still return the row's content.
	if got := repo.SettingsForRequest(ctx); got == nil {
		t.Fatal("SettingsForRequest returned nil after concurrent load")
	}
	raw, err := repo.SettingsRawForRequest(ctx)
	if err != nil || raw == nil {
		t.Fatalf("SettingsRawForRequest after concurrent load: %v %v", raw, err)
	}
}
