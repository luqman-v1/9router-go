package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"
	"time"

	"9router/proxy/internal/codexquota"
	"9router/proxy/internal/db"
	"9router/proxy/internal/dbtest"
	"9router/proxy/internal/handlers/chat"
	"9router/proxy/internal/schedule"
)

// newReactiveAdapterEnv boots a real ChatHandler over a temporary SQLite
// database, so the adapter is exercised through the same repo and refresh path
// production uses.
func newReactiveAdapterEnv(t *testing.T) (*chat.ChatHandler, *db.Repo, func()) {
	t.Helper()
	f, err := os.CreateTemp("", "test_reactive_*.sqlite")
	if err != nil {
		t.Fatalf("temp file: %v", err)
	}
	f.Close()
	d, err := db.OpenDatabase(f.Name())
	if err != nil {
		os.Remove(f.Name())
		t.Fatalf("OpenDatabase: %v", err)
	}
	cleanup := func() { d.Close(); os.Remove(f.Name()) }
	if err := dbtest.CreateTables(d); err != nil {
		cleanup()
		t.Fatal(err)
	}
	return chat.NewChatHandler(db.NewRepo(d)), db.NewRepo(d), cleanup
}

func addOAuthConn(t *testing.T, repo *db.Repo, id, provider, token string) {
	t.Helper()
	data := `{"accessToken":"` + token + `"}`
	if err := repo.CreateProviderConnectionFull(context.Background(), id, provider, "oauth", id, nil, data); err != nil {
		t.Fatalf("create connection: %v", err)
	}
}

func TestReactiveAdapterSkipsInactiveConnection(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "claude-1", "claude", "tok")

	// The endpoint counts every request; an inactive row must produce zero.
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":10,"resets_at":"2026-01-01T17:00:00Z"}}`))
	}))
	defer srv.Close()
	old := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = old }()

	// Flip the row inactive: the adapter must refuse to ping it, whatever the
	// settings map says, and must not touch the usage endpoint at all.
	if _, err := repo.RawDB().ExecContext(context.Background(),
		`UPDATE providerConnections SET isActive = 0 WHERE id = ?`, "claude-1"); err != nil {
		t.Fatalf("deactivate: %v", err)
	}

	d := NewDashboardReactiveDeps(h)
	pinged := false
	ping := func(ctx context.Context, provider, id string) error { pinged = true; return nil }
	cfg := schedule.Config{Connections: map[string]bool{"claude-1": true}}
	_, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, ping)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if did || pinged {
		t.Fatalf("inactive connection pinged: did=%v pinged=%v", did, pinged)
	}
	if hits != 0 {
		t.Fatalf("inactive connection hit the usage endpoint %d times, want 0", hits)
	}
}

func TestReactiveAdapterSkipsNonOAuthConnection(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	if err := repo.CreateProviderConnectionFull(context.Background(), "claude-key", "claude", "apikey", "k", nil, `{"apiKey":"sk-1"}`); err != nil {
		t.Fatalf("create: %v", err)
	}

	d := NewDashboardReactiveDeps(h)
	pinged := false
	ping := func(ctx context.Context, provider, id string) error { pinged = true; return nil }
	cfg := schedule.Config{Connections: map[string]bool{"claude-key": true}}
	_, did, err := d.ReactiveTick(context.Background(), "claude", "claude-key", cfg, schedule.ReactiveState{}, ping)
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	if did || pinged {
		t.Fatalf("non-oauth connection pinged: did=%v pinged=%v", did, pinged)
	}
}

// A Claude tick far from any reset reuses the cached window instead of asking
// the provider every minute, and a failing usage read enters the cooldown.
func TestReactiveAdapterClaudeRefreshAheadAndCooldown(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "claude-1", "claude", "tok")
	reactiveObsMu.Lock()
	delete(reactiveObs, "claude:claude-1")
	reactiveObsMu.Unlock()

	// The cached deadline is far in the future, so the refresh-ahead gate keeps
	// the second tick from refetching.
	far := time.Now().UTC().Add(2 * time.Hour).Format(time.RFC3339)
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":10,"resets_at":"` + far + `"}}`))
	}))
	defer srv.Close()
	old := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = old }()

	d := NewDashboardReactiveDeps(h)
	ping := func(ctx context.Context, provider, id string) error { return nil }
	cfg := schedule.Config{Connections: map[string]bool{"claude-1": true}}

	// First tick: no cached deadline, so the window is read (one hit).
	_, _, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, ping)
	if err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	if hits != 1 {
		t.Fatalf("first tick hits=%d want 1", hits)
	}

	// Second tick: far from the cached deadline and nothing pinged yet, so the
	// cached window is reused — no new hit.
	_, _, err = d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, ping)
	if err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	if hits != 1 {
		t.Fatalf("refresh-ahead gate failed: hits=%d want 1", hits)
	}
}

// A usage read failure marks the connection failed so the cooldown applies.
func TestReactiveAdapterUsageFailureCooldown(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "claude-1", "claude", "tok")
	// Clear any observation cached by an earlier test: the cache is keyed by
	// provider:connection and shared process-wide.
	reactiveObsMu.Lock()
	delete(reactiveObs, "claude:claude-1")
	reactiveObsMu.Unlock()
	// A closed server gives a transport error, which the adapter treats as a
	// connection failure and cools down.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	srv.Close()
	old := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = old }()

	d := NewDashboardReactiveDeps(h)
	ping := func(ctx context.Context, provider, id string) error { return nil }
	cfg := schedule.Config{Connections: map[string]bool{"claude-1": true}}

	state, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, ping)
	if err == nil {
		t.Fatal("want usage failure error")
	}
	if did {
		t.Fatal("pinged despite usage failure")
	}
	if state.FailedAt == "" {
		t.Fatal("usage failure did not set the cooldown marker")
	}
}

// claudeBlockingExhausted treats a spent weekly window as blocking and the 5h
// session window as the decision window.
func TestClaudeBlockingExhausted(t *testing.T) {
	quotas := map[string]any{
		"session (5h)": map[string]any{"remainingPercentage": 80.0},
		"weekly (7d)":  map[string]any{"remainingPercentage": 0.0},
	}
	if !claudeBlockingExhausted(quotas) {
		t.Fatal("spent weekly window must block")
	}
	quotas["weekly (7d)"] = map[string]any{"remainingPercentage": 40.0}
	if claudeBlockingExhausted(quotas) {
		t.Fatal("healthy weekly window must not block")
	}
	// A spent session window is the decision window, not a blocker.
	quotas["session (5h)"] = map[string]any{"remainingPercentage": 0.0}
	if claudeBlockingExhausted(quotas) {
		t.Fatal("session window is not a blocking window")
	}
}

// A Codex first tick reads the quota endpoint exactly once and never pings;
// the next tick pings only when the reset deadline slid by at least 30s and
// the 10m minimum interval has elapsed.
func TestReactiveAdapterCodexFirstObservationThenSlide(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "codex-1", "codex", "tok")

	// The cached deadline is far in the future, so the first read seeds it.
	seed := time.Now().UTC().Add(3 * time.Hour).Unix()
	body := func(reset int64) string {
		return `{"rate_limit":{"primary_window":{"used_percent":10,"reset_at":` +
			strconv.FormatInt(reset, 10) +
			`},"secondary_window":{"used_percent":10,"reset_at":` +
			strconv.FormatInt(reset, 10) + `}}}`
	}
	var hits int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body(seed)))
	}))
	defer srv.Close()
	old := codexquota.UsageURL
	codexquota.UsageURL = srv.URL
	defer func() { codexquota.UsageURL = old }()
	chat.ClearCodexQuotaCache()
	defer chat.ClearCodexQuotaCache()

	d := NewDashboardReactiveDeps(h)
	pinged := 0
	ping := func(ctx context.Context, provider, id string) error { pinged++; return nil }
	cfg := schedule.Config{Connections: map[string]bool{"codex-1": true}}

	// First tick: exactly one quota read, zero pings (cache-only).
	if _, did, err := d.ReactiveTick(context.Background(), "codex", "codex-1", cfg, schedule.ReactiveState{}, ping); err != nil {
		t.Fatalf("tick 1: %v", err)
	} else if did {
		t.Fatal("first observation pinged")
	}
	if hits != 1 {
		t.Fatalf("first tick reads=%d want 1", hits)
	}
	if pinged != 0 {
		t.Fatalf("first tick pings=%d want 0", pinged)
	}

	// The 30s minimum refresh interval inside RefreshCodexQuota would serve the
	// cached window; clear it so the next tick performs a real read.
	chat.ClearCodexQuotaCache()
	// Deadline slides 60s (over the 30s drift) but only 1m elapsed: the 10m
	// minimum interval blocks the ping.
	slide := time.Now().UTC().Add(3*time.Hour + time.Minute).Unix()
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body(slide)))
	})
	state2, _, err := d.ReactiveTick(context.Background(), "codex", "codex-1", cfg, schedule.ReactiveState{LastPingAt: time.Now().UTC().Format(time.RFC3339Nano)}, ping)
	if err != nil {
		t.Fatalf("tick 2: %v", err)
	}
	_ = state2
	if pinged != 0 {
		t.Fatalf("ping inside 10m interval: pings=%d want 0", pinged)
	}

	// A pinged marker 11m ago plus a fresh slide: the ping fires.
	chat.ClearCodexQuotaCache()
	slide2 := time.Now().UTC().Add(5 * time.Hour).Unix()
	srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body(slide2)))
	})
	state := schedule.ReactiveState{
		LastPingAt:  time.Now().UTC().Add(-11 * time.Minute).Format(time.RFC3339Nano),
		LastResetAt: time.Now().UTC().Add(3 * time.Hour).Format(time.RFC3339),
	}
	if _, did, err := d.ReactiveTick(context.Background(), "codex", "codex-1", cfg, state, ping); err != nil {
		t.Fatalf("tick 3: %v", err)
	} else if !did || pinged != 1 {
		t.Fatalf("slide after interval: did=%v pings=%d want true/1", did, pinged)
	}
}

// Two enabled Codex connections must keep their own observation baselines: a
// tick for one must not prune the other's cache entry. A removed connection's
// entry is dropped on the next pass.
func TestReactiveAdapterKeepsPeerBaselinesAndPrunesRemoved(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "codex-1", "codex", "tok1")
	addOAuthConn(t, repo, "codex-2", "codex", "tok2")
	reactiveObsMu.Lock()
	delete(reactiveObs, "codex:codex-1")
	delete(reactiveObs, "codex:codex-2")
	reactiveObsMu.Unlock()

	seed := time.Now().UTC().Add(3 * time.Hour).Unix()
	body := `{"rate_limit":{"primary_window":{"used_percent":10,"reset_at":` +
		strconv.FormatInt(seed, 10) +
		`},"secondary_window":{"used_percent":10,"reset_at":` +
		strconv.FormatInt(seed, 10) + `}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	old := codexquota.UsageURL
	codexquota.UsageURL = srv.URL
	defer func() { codexquota.UsageURL = old }()
	chat.ClearCodexQuotaCache()
	defer chat.ClearCodexQuotaCache()

	d := NewDashboardReactiveDeps(h)
	ping := func(ctx context.Context, provider, id string) error { return nil }
	cfg := schedule.Config{Connections: map[string]bool{"codex-1": true, "codex-2": true}}

	// First tick for codex-1 seeds its baseline.
	if _, _, err := d.ReactiveTick(context.Background(), "codex", "codex-1", cfg, schedule.ReactiveState{}, ping); err != nil {
		t.Fatalf("tick codex-1: %v", err)
	}
	// First tick for codex-2 seeds its baseline.
	if _, _, err := d.ReactiveTick(context.Background(), "codex", "codex-2", cfg, schedule.ReactiveState{}, ping); err != nil {
		t.Fatalf("tick codex-2: %v", err)
	}
	reactiveObsMu.RLock()
	_, ok1 := reactiveObs["codex:codex-1"]
	_, ok2 := reactiveObs["codex:codex-2"]
	reactiveObsMu.RUnlock()
	if !ok1 || !ok2 {
		t.Fatalf("peer baseline lost: codex-1=%v codex-2=%v", ok1, ok2)
	}

	// A pass with only codex-1 enabled prunes codex-2's entry.
	PruneReactiveObservations(map[string]struct{}{"codex:codex-1": {}})
	reactiveObsMu.RLock()
	_, ok1 = reactiveObs["codex:codex-1"]
	_, ok2 = reactiveObs["codex:codex-2"]
	reactiveObsMu.RUnlock()
	if !ok1 || ok2 {
		t.Fatalf("prune wrong: codex-1=%v codex-2=%v want true/false", ok1, ok2)
	}
}

// A Claude caught-up deadline survives a failed ping: the failure marker is set
// but LastResetAt is not consumed, so once the cooldown passes the catch-up
// still fires.
func TestReactiveAdapterClaudeCatchUpSurvivesFailedPing(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "claude-1", "claude", "tok")
	reactiveObsMu.Lock()
	delete(reactiveObs, "claude:claude-1")
	reactiveObsMu.Unlock()

	// Deadline already passed: the tick is inside the catch-up window.
	past := time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":10,"resets_at":"` + past + `"}}`))
	}))
	defer srv.Close()
	old := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = old }()

	d := NewDashboardReactiveDeps(h)
	pingErr := errors.New("ping boom")
	cfg := schedule.Config{Connections: map[string]bool{"claude-1": true}}

	// First tick reads the window and seeds the cache; a no-op ping keeps the
	// deadline unconsumed so the next tick can exercise the failure path.
	noop := func(ctx context.Context, provider, id string) error { return nil }
	if _, _, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, noop); err != nil {
		t.Fatalf("tick 1: %v", err)
	}
	ping := func(ctx context.Context, provider, id string) error { return pingErr }
	// Second tick: the deadline is due, the ping fails, the failure marker is
	// set and LastResetAt is untouched.
	state, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, ping)
	if err == nil {
		t.Fatal("want ping error")
	}
	if did {
		t.Fatal("failed ping reported success")
	}
	if state.FailedAt == "" {
		t.Fatal("failed ping did not set the cooldown marker")
	}
	if state.LastResetAt != "" {
		t.Fatalf("failed ping consumed the deadline: %q", state.LastResetAt)
	}

	// After the cooldown, the same due deadline catches up.
	state.FailedAt = time.Now().UTC().Add(-20 * time.Minute).Format(time.RFC3339Nano)
	ok := false
	ping = func(ctx context.Context, provider, id string) error { ok = true; return nil }
	if _, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, state, ping); err != nil {
		t.Fatalf("tick 3: %v", err)
	} else if !did || !ok {
		t.Fatalf("catch-up after cooldown: did=%v ok=%v want true/true", did, ok)
	}
}

// A 429 with Retry-After extends the cooldown beyond the house floor.
func TestReactiveAdapterClaudeRetryAfterExtendsCooldown(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "claude-1", "claude", "tok")
	reactiveObsMu.Lock()
	delete(reactiveObs, "claude:claude-1")
	reactiveObsMu.Unlock()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()
	old := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = old }()

	d := NewDashboardReactiveDeps(h)
	ping := func(ctx context.Context, provider, id string) error { return nil }
	cfg := schedule.Config{Connections: map[string]bool{"claude-1": true}}

	state, _, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, ping)
	if err == nil {
		t.Fatal("want rate-limit error")
	}
	failedAt := parseReactiveTime(state.FailedAt)
	// The marker is an hour out, well past the 15m house floor.
	if d := time.Until(failedAt); d < 50*time.Minute {
		t.Fatalf("Retry-After not honoured: cooldown=%v", d)
	}
}
