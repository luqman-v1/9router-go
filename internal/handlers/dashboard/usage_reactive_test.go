package dashboard

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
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

// A spent Claude weekly window must not suppress a session ping: the pinned
// upstream config gives the blocking-window rule to Codex alone.
func TestReactiveAdapterClaudeWeeklyDoesNotBlock(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "claude-1", "claude", "tok")
	reactiveObsMu.Lock()
	delete(reactiveObs, "claude:claude-1")
	reactiveObsMu.Unlock()

	due := time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":10,"resets_at":"` + due + `"},` +
			`"seven_day":{"utilization":100,"resets_at":"` + due + `"}}`))
	}))
	defer srv.Close()
	old := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = old }()

	d := NewDashboardReactiveDeps(h)
	pinged := false
	ping := func(ctx context.Context, provider, id string) error { pinged = true; return nil }
	cfg := schedule.Config{Connections: map[string]bool{"claude-1": true}}

	// Seed the cache with a no-op ping, then the due tick must still ping even
	// though the weekly window is spent.
	noop := func(ctx context.Context, provider, id string) error { return nil }
	if _, _, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, noop); err != nil {
		t.Fatalf("seed tick: %v", err)
	}
	if _, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, ping); err != nil {
		t.Fatalf("due tick: %v", err)
	} else if !did || !pinged {
		t.Fatalf("spent weekly blocked the session ping: did=%v pinged=%v", did, pinged)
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

// A Claude caught-up deadline A survives a failed ping: usage has already
// rolled over to B, so the cache holds B while the marker still says A. After
// the cooldown the catch-up fires against A, and on success the marker moves
// to B and the failure marker clears.
func TestReactiveAdapterClaudeCatchUpSurvivesFailedPing(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "claude-1", "claude", "tok")
	reactiveObsMu.Lock()
	delete(reactiveObs, "claude:claude-1")
	reactiveObsMu.Unlock()

	now := time.Now().UTC()
	a := now.Add(-1 * time.Minute).Format(time.RFC3339) // due, unpinged
	b := now.Add(2 * time.Hour).Format(time.RFC3339)    // the window usage reports
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"five_hour":{"utilization":10,"resets_at":"` + b + `"}}`))
	}))
	defer srv.Close()
	old := claudeUsageURL
	claudeUsageURL = srv.URL
	defer func() { claudeUsageURL = old }()

	d := NewDashboardReactiveDeps(h)
	cfg := schedule.Config{Connections: map[string]bool{"claude-1": true}}
	pingErr := errors.New("ping boom")

	// Tick 1: the cache holds the due A and usage reports B. The catch-up pings
	// A and fails: A stays the marked pending deadline, B becomes the cache.
	reactiveObsMu.Lock()
	reactiveObs["claude:claude-1"] = reactiveObservation{remaining: 10, resetAt: a}
	reactiveObsMu.Unlock()
	failing := func(ctx context.Context, provider, id string) error { return pingErr }
	got, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, schedule.ReactiveState{}, failing)
	if err == nil {
		t.Fatal("want ping error")
	}
	if did {
		t.Fatal("failed ping reported success")
	}
	if got.LastResetAt != "" {
		t.Fatalf("failed ping must not consume the deadline: got %q want empty", got.LastResetAt)
	}
	if got.FailedAt == "" {
		t.Fatal("failed ping did not set the cooldown marker")
	}
	// The failed ping keeps the pending A cached, so the next tick still sees A
	// as cachedReset and the catch-up can fire again after the cooldown.
	reactiveObsMu.RLock()
	cached := reactiveObs["claude:claude-1"].resetAt
	reactiveObsMu.RUnlock()
	if cached != a {
		t.Fatalf("failed ping must keep the pending deadline cached: got %q want %q", cached, a)
	}
	readsAfterFailure := hits.Load()

	// Tick 2: inside the cooldown, nothing happens and the endpoint is not read.
	pinged := false
	ping := func(ctx context.Context, provider, id string) error { pinged = true; return nil }
	if _, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, got, ping); err != nil {
		t.Fatalf("tick 2: %v", err)
	} else if did || pinged {
		t.Fatalf("pinged inside the cooldown: did=%v pinged=%v", did, pinged)
	}
	if hits.Load() != readsAfterFailure {
		t.Fatal("a cooling-down tick must not reach the usage endpoint")
	}

	// Tick 3: cooldown over. The cache holds B (not due) but the marker still
	// says A, so the pending A catches up; success marks B.
	got.FailedAt = now.Add(-20 * time.Minute).Format(time.RFC3339Nano)
	ok, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, got, ping)
	if err != nil {
		t.Fatalf("tick 3: %v", err)
	}
	if !did || !pinged {
		t.Fatalf("catch-up after cooldown: did=%v pinged=%v want true/true", did, pinged)
	}
	// Success marks the deadline that was caught up (A); B is the cache baseline.
	if ok.LastResetAt != a {
		t.Fatalf("success must mark the caught-up deadline: got %q want %q", ok.LastResetAt, a)
	}
	if ok.FailedAt != "" {
		t.Fatalf("success must clear the failure marker: %q", ok.FailedAt)
	}
	reactiveObsMu.RLock()
	cachedAfter := reactiveObs["claude:claude-1"].resetAt
	reactiveObsMu.RUnlock()
	if cachedAfter != b {
		t.Fatalf("success must cache the fresh deadline: got %q want %q", cachedAfter, b)
	}
	if ok.LastPingAt == "" {
		t.Fatal("success must stamp LastPingAt")
	}
}

// A 429 with Retry-After sets the next eligibility to max(15m, Retry-After):
// no retry one second before the boundary, allowed at it.
func TestReactiveAdapterClaudeRetryAfterBoundary(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "claude-1", "claude", "tok")
	// Seed a due baseline so the refresh-ahead gate lets the first tick read.
	reactiveObsMu.Lock()
	reactiveObs["claude:claude-1"] = reactiveObservation{
		remaining: 10,
		resetAt:   time.Now().UTC().Add(-time.Minute).Format(time.RFC3339),
	}
	reactiveObsMu.Unlock()

	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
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
	if remaining := time.Until(failedAt); remaining < 55*time.Minute {
		t.Fatalf("Retry-After not honoured: cooldown=%v", remaining)
	}

	// One second before the boundary: the cooldown has not elapsed, so no
	// request is made.
	hitsBefore := hits.Load()
	state.FailedAt = time.Now().UTC().Add(time.Second).Format(time.RFC3339Nano)
	if _, did, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, state, ping); err != nil {
		t.Fatalf("tick before boundary: %v", err)
	} else if did {
		t.Fatal("retried before the Retry-After boundary")
	}
	if hits.Load() != hitsBefore {
		t.Fatal("a cooling-down tick must not reach the usage endpoint")
	}

	// Just past the boundary: the tick is allowed through (and 429s again).
	state.FailedAt = time.Now().UTC().Add(-time.Millisecond).Format(time.RFC3339Nano)
	if _, _, err := d.ReactiveTick(context.Background(), "claude", "claude-1", cfg, state, ping); err == nil {
		t.Fatal("expected the endpoint to be reached at the boundary")
	}
	if hits.Load() == hitsBefore {
		t.Fatal("boundary tick did not reach the usage endpoint")
	}
}

// parseRetryAfter rejects garbage and caps an overflowing delta.
func TestParseRetryAfter(t *testing.T) {
	now := time.Now().UTC()
	cases := []struct {
		name string
		in   string
		want time.Duration
	}{
		{"empty", "", 0},
		{"garbage", "soon", 0},
		{"negative", "-5", 0},
		{"seconds", "120", 2 * time.Minute},
		{"overflow", "999999999999", maxRetryAfter},
		{"past date", now.Add(-time.Hour).UTC().Format(http.TimeFormat), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseRetryAfter(tc.in, now); got != tc.want {
				t.Fatalf("parseRetryAfter(%q) = %v, want %v", tc.in, got, tc.want)
			}
		})
	}
}

// A distinct reset minute whose deadline slid forward is a new window, but the
// 10m Codex minimum interval holds the ping until the boundary: nothing fires
// one second before it, the ping fires at it.
func TestReactiveAdapterCodexDistinctMinuteHeldUntilIntervalBoundary(t *testing.T) {
	h, repo, cleanup := newReactiveAdapterEnv(t)
	defer cleanup()
	addOAuthConn(t, repo, "codex-1", "codex", "tok")

	// The cached deadline is a full minute below the reading, so the slide is on
	// a distinct normalized minute and clears the 30s drift threshold.
	cachedReset := time.Now().UTC().Add(2 * time.Hour).Truncate(time.Minute).Format(time.RFC3339)
	resetAt := time.Now().UTC().Add(2*time.Hour + time.Minute).Format(time.RFC3339)
	body := `{"rate_limit":{"primary_window":{"used_percent":10,"reset_at":"` + resetAt +
		`"},"secondary_window":{"used_percent":10,"reset_at":"` + resetAt + `"}}}`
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

	seed := func() {
		reactiveObsMu.Lock()
		reactiveObs["codex:codex-1"] = reactiveObservation{remaining: 90, resetAt: cachedReset}
		reactiveObsMu.Unlock()
		chat.ClearCodexQuotaCache()
	}

	d := NewDashboardReactiveDeps(h)
	pinged := false
	ping := func(ctx context.Context, provider, id string) error { pinged = true; return nil }
	cfg := schedule.Config{Connections: map[string]bool{"codex-1": true}}
	state := schedule.ReactiveState{
		LastPingAt:  time.Now().UTC().Add(-10*time.Minute + time.Second).Format(time.RFC3339Nano),
		LastResetAt: cachedReset,
	}

	// One second before the 10m boundary: the slide is a new window, but the
	// minimum interval still holds the ping.
	seed()
	if _, did, err := d.ReactiveTick(context.Background(), "codex", "codex-1", cfg, state, ping); err != nil {
		t.Fatalf("tick before boundary: %v", err)
	} else if did || pinged {
		t.Fatalf("pinged before the 10m boundary: did=%v pinged=%v", did, pinged)
	}

	// At the boundary: the same distinct-minute slide is eligible and pings.
	seed()
	state.LastPingAt = time.Now().UTC().Add(-10 * time.Minute).Format(time.RFC3339Nano)
	got, did, err := d.ReactiveTick(context.Background(), "codex", "codex-1", cfg, state, ping)
	if err != nil {
		t.Fatalf("tick at boundary: %v", err)
	}
	if !did || !pinged {
		t.Fatalf("ping at the 10m boundary: did=%v pinged=%v want true/true", did, pinged)
	}
	if got.LastResetAt != resetAt {
		t.Fatalf("boundary ping marked %q, want the fresh deadline %q", got.LastResetAt, resetAt)
	}
}

// A reported exhausted weekly window blocks the Codex ping; a healthy weekly
// window and an account that reports no weekly window at all both permit it.
func TestReactiveAdapterCodexWeeklyExhaustionBlocks(t *testing.T) {
	now := time.Now().UTC()
	cachedReset := now.Add(-2 * time.Hour).Truncate(time.Minute).Format(time.RFC3339)
	resetAt := now.Add(-30 * time.Second).Format(time.RFC3339)
	cases := []struct {
		name       string
		weekly     string
		wantPinged bool
	}{
		{"exhausted weekly blocks", `"secondary_window":{"used_percent":100,"reset_at":"` + resetAt + `"}`, false},
		{"healthy weekly permits", `"secondary_window":{"used_percent":10,"reset_at":"` + resetAt + `"}`, true},
		{"missing weekly permits", ``, true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, repo, cleanup := newReactiveAdapterEnv(t)
			defer cleanup()
			addOAuthConn(t, repo, "codex-1", "codex", "tok")
			reactiveObsMu.Lock()
			reactiveObs["codex:codex-1"] = reactiveObservation{remaining: 90, resetAt: cachedReset}
			reactiveObsMu.Unlock()

			// The JSON tail is fixed, so the weekly window is the only variable:
			// present-and-spent, present-and-healthy, or absent.
			fields := []string{`"primary_window":{"used_percent":10,"reset_at":"` + resetAt + `"}`}
			if tc.weekly != "" {
				fields = append(fields, tc.weekly)
			}
			body := `{"rate_limit":{` + strings.Join(fields, ",") + `}}`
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
			pinged := false
			ping := func(ctx context.Context, provider, id string) error { pinged = true; return nil }
			cfg := schedule.Config{Connections: map[string]bool{"codex-1": true}}
			// The 10m interval has elapsed and the deadline slid by 2h: only the
			// weekly window can hold this ping back.
			state := schedule.ReactiveState{
				LastPingAt:  now.Add(-11 * time.Minute).Format(time.RFC3339Nano),
				LastResetAt: cachedReset,
			}

			if _, did, err := d.ReactiveTick(context.Background(), "codex", "codex-1", cfg, state, ping); err != nil {
				t.Fatalf("tick: %v", err)
			} else if did != tc.wantPinged || pinged != tc.wantPinged {
				t.Fatalf("did=%v pinged=%v want %v", did, pinged, tc.wantPinged)
			}
		})
	}
}
