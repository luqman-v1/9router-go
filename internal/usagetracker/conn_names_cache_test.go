package usagetracker

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"9router/proxy/internal/db"
)

// newConnNamesTestRepo builds a real SQLite repo seeded with n named
// connections, so GetProviderConnections exercises the same per-row hydration
// the production read does.
func newConnNamesTestRepo(t *testing.T, n int) (*db.Repo, []string) {
	t.Helper()
	database, err := db.OpenDatabase(filepath.Join(t.TempDir(), "conn-names.sqlite"))
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := db.EnsureCoreSchema(database); err != nil {
		t.Fatalf("ensure schema: %v", err)
	}
	repo := db.NewRepo(database)
	ctx := context.Background()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("conn-%02d-%s", i, time.Now().Format("150405.000000000"))
		prio := i % 7
		if err := repo.CreateProviderConnectionFull(ctx,
			id, "probe-provider", "apikey", fmt.Sprintf("Account %02d", i), &prio, `{"apiKey":"sk-test"}`,
		); err != nil {
			t.Fatalf("seed: %v", err)
		}
		ids = append(ids, id)
	}
	return repo, ids
}

// TestTrackPendingNotBlockedWhileConnectionsCached pins the lock-scope half of
// issue #2853: the connection-name read must not run under the tracker's read
// lock, so TrackPending writers never wait behind a SQLite read. Pristine code
// re-reads the connections table on every GetActiveState while holding RLock,
// putting every writer behind those reads.
func TestTrackPendingNotBlockedWhileConnectionsCached(t *testing.T) {
	repo, _ := newConnNamesTestRepo(t, 300)
	tracker := NewTracker()
	// Warm the ring seed and (post-fix) the connection-name cache.
	for i := 0; i < 3; i++ {
		tracker.GetActiveState(repo)
	}

	stop := make(chan struct{})
	readerDone := make(chan struct{})
	for range 4 {
		go func() {
			for {
				select {
				case <-stop:
					return
				default:
					tracker.GetActiveState(repo)
				}
			}
		}()
	}
	go func() {
		<-stop
		close(readerDone)
	}()

	const writerOps = 50
	start := time.Now()
	for i := 0; i < writerOps; i++ {
		tracker.TrackPending("m", "p", "conn-x", true, false)
		tracker.TrackPending("m", "p", "conn-x", false, false)
	}
	perOp := time.Since(start) / (writerOps * 2)
	close(stop)
	<-readerDone

	t.Logf("TrackPending average per op under concurrent reads: %v", perOp)
	if perOp > 500*time.Microsecond {
		t.Fatalf("TrackPending averaged %v per op while connection reads ran; the read must not hold the tracker read lock (want <= 500µs)", perOp)
	}
}

// TestConnNamesCacheServesStaleWithinTTL pins the cache half: within the TTL a
// dashboard rename must not yet be visible to the usage payload — the map is
// served from cache, matching webhook's settings cache. Pristine code re-reads
// per call and shows the rename immediately.
func TestConnNamesCacheServesStaleWithinTTL(t *testing.T) {
	repo, ids := newConnNamesTestRepo(t, 1)
	tracker := NewTracker()
	tracker.TrackPending("m", "p", ids[0], true, false)

	if state := tracker.GetActiveState(repo); state.ActiveRequests[0].Account != "Account 00" {
		t.Fatalf("expected the seeded connection name, got %q", state.ActiveRequests[0].Account)
	}
	prio := 1
	if err := repo.UpdateProviderConnection(ids[0], "Renamed Account", &prio, true, `{"apiKey":"sk-test"}`); err != nil {
		t.Fatalf("rename connection: %v", err)
	}
	if state := tracker.GetActiveState(repo); state.ActiveRequests[0].Account != "Account 00" {
		t.Fatalf("within the TTL the cached name must still be served, got %q", state.ActiveRequests[0].Account)
	}
	// A dashboard save invalidates immediately: the renamed account must show
	// up on the very next payload build, not at the next TTL window.
	tracker.InvalidateConnNames()
	if state := tracker.GetActiveState(repo); state.ActiveRequests[0].Account != "Renamed Account" {
		t.Fatalf("after invalidation the refreshed name must be served, got %q", state.ActiveRequests[0].Account)
	}
}

// TestConnNamesTTLExpiry pins the TTL half: after the window lapses the map is
// re-read even without an explicit invalidation, so the payload resolves
// account names again.
func TestConnNamesTTLExpiry(t *testing.T) {
	oldTTL := connNamesTTL
	connNamesTTL = 10 * time.Millisecond
	t.Cleanup(func() { connNamesTTL = oldTTL })

	repo, ids := newConnNamesTestRepo(t, 1)
	tracker := NewTracker()
	tracker.TrackPending("m", "p", ids[0], true, false)

	if state := tracker.GetActiveState(repo); state.ActiveRequests[0].Account != "Account 00" {
		t.Fatalf("expected the seeded connection name, got %q", state.ActiveRequests[0].Account)
	}
	prio := 1
	if err := repo.UpdateProviderConnection(ids[0], "Renamed Account", &prio, true, `{"apiKey":"sk-test"}`); err != nil {
		t.Fatalf("rename connection: %v", err)
	}
	time.Sleep(3 * connNamesTTL)
	if state := tracker.GetActiveState(repo); state.ActiveRequests[0].Account != "Renamed Account" {
		t.Fatalf("after the TTL the map must be re-read, got %q", state.ActiveRequests[0].Account)
	}
}

// TestTrackPendingNotBlockedBySlowConnRead is the acceptance proof for the
// lock-scope half: with an in-flight (sleeping) connection read, TrackPending
// must complete without waiting for the broadcast build to finish. The read
// now runs outside t.mu, so the writer takes the lock immediately.
func TestTrackPendingNotBlockedBySlowConnRead(t *testing.T) {
	repo, _ := newConnNamesTestRepo(t, 1)
	tracker := NewTracker()

	oldRead := connNamesRead
	connNamesRead = func(*db.Repo) map[string]string {
		time.Sleep(300 * time.Millisecond)
		return map[string]string{}
	}
	t.Cleanup(func() { connNamesRead = oldRead })

	done := make(chan struct{})
	go func() {
		tracker.GetActiveState(repo)
		close(done)
	}()
	time.Sleep(50 * time.Millisecond) // the reader is inside the slow read

	start := time.Now()
	tracker.TrackPending("m", "p", "conn-x", true, false)
	elapsed := time.Since(start)
	<-done

	if elapsed > 150*time.Millisecond {
		t.Fatalf("TrackPending blocked %v behind the in-flight connection read (want <= 150ms)", elapsed)
	}
}
