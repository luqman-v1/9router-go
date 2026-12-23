package proxy

import (
	"strconv"
	"testing"
	"time"
)

func TestStableOpenCodeSessionIDReMintKeepsSingleOrderEntry(t *testing.T) {
	origTTL := opencodeStableSessionTTL
	t.Cleanup(func() { opencodeStableSessionTTL = origTTL })

	const key = "order-test-key"
	id1 := StableOpenCodeSessionID(key)

	// Filler connections so K's stale order position sits behind live ones
	// and the eviction churn lands on them, not on K.
	for i := range 1000 {
		StableOpenCodeSessionID("order-test-filler-a-" + strconv.Itoa(i))
	}

	opencodeStableSessionTTL = time.Nanosecond
	time.Sleep(2 * time.Millisecond)
	id2 := StableOpenCodeSessionID(key) // expired entry is recycled
	opencodeStableSessionTTL = origTTL
	if id2 == id1 {
		t.Fatalf("re-mint returned the expired id %s", id2)
	}

	opencodeStableMu.Lock()
	dups := 0
	for _, k := range opencodeStableOrder {
		if k == key {
			dups++
		}
	}
	opencodeStableMu.Unlock()
	if dups != 1 {
		t.Errorf("opencodeStableOrder holds %d entries for the re-minted key, want 1", dups)
	}

	for i := range 100 {
		StableOpenCodeSessionID("order-test-filler-b-" + strconv.Itoa(i))
	}

	if id3 := StableOpenCodeSessionID(key); id3 != id2 {
		t.Errorf("eviction destroyed the live stable session: %s was re-minted as %s", id2, id3)
	}

	opencodeStableMu.Lock()
	defer opencodeStableMu.Unlock()
	seen := make(map[string]int)
	for _, k := range opencodeStableOrder {
		seen[k]++
	}
	for k, n := range seen {
		if n > 1 {
			t.Errorf("opencodeStableOrder holds %s %d times, want 1", k, n)
		}
	}
}
