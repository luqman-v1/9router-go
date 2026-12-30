package dashboard

import (
	"testing"
	"time"
)

// The snapshot expires: a read after the TTL reflects rows written since the
// first read. The clock is injected so the proof costs no sleep.
func TestMonitoringCacheExpires(t *testing.T) {
	repo, cleanup := setupTestDB(t)
	defer cleanup()
	exec := seedMonitoringFixture(t, repo)

	h := NewDashboardHandler(repo)
	now := time.Now()
	h.monitoringNow = func() time.Time { return now }
	router := setupTestRouterWith(repo, h)

	body, _ := monitoringGet(t, router)
	if got := monitoringNum(t, body, "combos", "total"); got != 1 {
		t.Fatalf("fresh combos.total = %v, want 1", got)
	}

	ts := now.UTC().Format(time.RFC3339)
	exec(`INSERT INTO combos (id, name, kind, models, createdAt, updatedAt)
		VALUES ('combo-2', 'Second', 'llm', '[]', ?, ?)`, ts, ts)

	// 4s later, still inside the 5s TTL: cached.
	now = now.Add(4 * time.Second)
	cached, _ := monitoringGet(t, router)
	if got := monitoringNum(t, cached, "combos", "total"); got != 1 {
		t.Errorf("cached combos.total = %v, want 1 (4s < 5s TTL)", got)
	}

	// 6s after the first read: the snapshot expired, the new row shows.
	now = now.Add(2 * time.Second)
	expired, _ := monitoringGet(t, router)
	if got := monitoringNum(t, expired, "combos", "total"); got != 2 {
		t.Errorf("expired combos.total = %v, want 2 (6s > 5s TTL)", got)
	}
}
