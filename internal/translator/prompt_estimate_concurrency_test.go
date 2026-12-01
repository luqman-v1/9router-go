package translator

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestPromptEstimateForReturnsAndForgets pins the accessor contract: a seeded
// estimate is returned exactly once, then forgotten; unknown and empty keys
// report 0.
func TestPromptEstimateForReturnsAndForgets(t *testing.T) {
	resetPruneState(t)

	if got := promptEstimateFor("never-seeded"); got != 0 {
		t.Fatalf("unknown key: got %d, want 0", got)
	}
	if got := promptEstimateFor(""); got != 0 {
		t.Fatalf("empty key: got %d, want 0", got)
	}

	SeedStreamPromptEstimate("session-1", 1234)
	if got := promptEstimateFor("session-1"); got != 1234 {
		t.Fatalf("seeded key: got %d, want 1234", got)
	}
	if got := promptEstimateFor("session-1"); got != 0 {
		t.Fatalf("second read must forget: got %d, want 0", got)
	}
}

// TestPromptEstimateForConcurrentWithPrune pins the #1632 fix:
// promptEstimateFor deletes from promptEstimates while the caller no longer
// holds statesMu, and pruneStaleStatesLocked iterates the same map under it.
// With concurrent streams the unlocked delete (or read) races the prune pass
// into a process-fatal "concurrent map iteration and map write". Run with
// -race (the CI race job does: go test -race ./...): the pre-fix accessor is
// flagged here, the locked one is not. A sequential test cannot see this.
func TestPromptEstimateForConcurrentWithPrune(t *testing.T) {
	resetPruneState(t)

	// Hold promptEstimates above the 50-entry prune threshold for the whole
	// run, so every locked pass actually iterates the map: 200 re-seeded
	// "live" keys keep the map populated while the accessors drain the
	// "seed" batch.
	statesMu.Lock()
	for i := 0; i < 100; i++ {
		promptEstimates[fmt.Sprintf("seed-%d", i)] = promptEstimate{tokens: 10, createdAt: time.Now()}
	}
	statesMu.Unlock()

	const iters = 2000
	var wg sync.WaitGroup

	// Locked traffic: re-seed (locked write) and prune (locked iteration),
	// the pair the unlocked accessor must not race.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < iters; i++ {
			SeedStreamPromptEstimate(fmt.Sprintf("live-%d", i%200), 1)
			statesMu.Lock()
			pruneStaleStatesLocked()
			statesMu.Unlock()
		}
	}()

	// Unlocked traffic before the fix: promptEstimateFor on the drained
	// "seed" keys (read+delete without statesMu) from eight streams.
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				promptEstimateFor(fmt.Sprintf("seed-%d", (g+i)%100))
			}
		}(g)
	}

	wg.Wait()

	// The map must remain internally consistent: a freshly seeded estimate
	// survives the storm and is handed back exactly once.
	SeedStreamPromptEstimate("after-storm", 77)
	if got := promptEstimateFor("after-storm"); got != 77 {
		t.Fatalf("after storm: got %d, want 77", got)
	}
}
