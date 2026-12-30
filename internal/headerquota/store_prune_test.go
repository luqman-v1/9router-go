package headerquota

import (
	"testing"
	"time"
)

// TestUpdatePrunesStaleSnapshots pins issue #2816: the snapshot cache grows
// forever unless Update itself sweeps. A reading past the retention window is
// dropped when the next Update runs; a fresh reading survives. The stale entry
// is planted directly under the store lock — the same shape production entries
// have, only with an UpdatedAt the clock has moved past.
func TestUpdatePrunesStaleSnapshots(t *testing.T) {
	ClearAll()
	stale := time.Now().UTC().Add(-(snapshotRetention + time.Hour))

	store.mu.Lock()
	store.snapshots["conn-a"] = Snapshot{
		Used:      10,
		Total:     100,
		HasUsed:   true,
		HasTotal:  true,
		ResetAt:   "2026-12-11T00:00:00Z",
		UpdatedAt: stale,
	}
	store.mu.Unlock()

	if _, ok := Update("conn-b", quotaHeader("100", "10", "90", "1795910400"), megaNames); !ok {
		t.Fatal("Update(conn-b) must store a fresh reading")
	}

	if _, ok := SnapshotFor("conn-a"); ok {
		t.Error("stale snapshot for conn-a survived the sweep")
	}
	snap, ok := SnapshotFor("conn-b")
	if !ok {
		t.Fatal("fresh snapshot for conn-b was evicted")
	}
	if snap.UpdatedAt.Before(time.Now().UTC().Add(-time.Minute)) {
		t.Errorf("conn-b UpdatedAt = %v, want a fresh timestamp", snap.UpdatedAt)
	}
}
