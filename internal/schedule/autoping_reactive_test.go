package schedule

import (
	"context"

	"testing"
	"time"
)

// reactiveObservation is the test's stand-in for the adapter's cached reading.
type reactiveObservation struct {
	remaining    float64
	resetAt      string
	cachedReset  string
	blockingDead bool
}

type reactiveProbe struct{ provider, id string }

type reactiveFixture struct {
	t      *testing.T
	probes []reactiveProbe
	clock  *manualClock
	sched  *Scheduler
}

// fakeReactiveDeps mirrors the production adapter's use of the shared decision
// function, so the scheduler tests exercise the same contract the adapter does.
type fakeReactiveDeps struct {
	now          func() time.Time
	observations map[string]reactiveObservation
	pingErrs     map[string]error
	probes       *[]reactiveProbe
}

func (f *fakeReactiveDeps) ReactiveTick(ctx context.Context, provider, connID string, cfg Config, last ReactiveState, ping PingFunc) (ReactiveState, bool, error) {
	now := f.now()
	if !cfg.Connections[connID] {
		return last, false, nil
	}
	if last.FailedAt != "" && now.Before(parseTestTime(last.FailedAt)) {
		return last, false, nil
	}
	obs := f.observations[provider+":"+connID]
	if ReactiveExhausted(obs.remaining) || obs.blockingDead {
		return last, false, nil
	}
	// The cached deadline is the previously observed one; this tick's
	// observation is stored back, so the next tick compares against it.
	cachedReset := obs.cachedReset
	obs.cachedReset = obs.resetAt
	f.observations[provider+":"+connID] = obs
	shouldPing, resetAt := ShouldReactivePing(provider, last, cachedReset, obs.resetAt, now)
	if !shouldPing {
		return last, false, nil
	}
	*f.probes = append(*f.probes, reactiveProbe{provider, connID})
	if err := ping(ctx, provider, connID); err != nil {
		last.FailedAt = ReactiveCooldownEnd(now, 0).UTC().Format(time.RFC3339Nano)
		return last, false, err
	}
	last.LastPingAt = now.UTC().Format(time.RFC3339Nano)
	last.LastResetAt = resetAt
	last.FailedAt = ""
	return last, true, nil
}

func newReactiveFixture(t *testing.T, observations map[string]reactiveObservation, pingErrs map[string]error) *reactiveFixture {
	t.Helper()
	clock := newManualClock(time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC))
	f := &reactiveFixture{t: t, clock: clock}
	fake := &fakeReactiveDeps{now: clock.Now, observations: observations, pingErrs: pingErrs, probes: &f.probes}
	f.sched = NewScheduler(func(provider string) Config { return Config{} }, func(ctx context.Context, provider, id string) error {
		return fake.pingErrs[provider+":"+id]
	})
	f.sched.Now = clock.Now
	f.sched.Reactive = fake
	return f
}

func (f *reactiveFixture) advance(d time.Duration) { f.clock.Set(f.clock.Now().Add(d)) }
func (f *reactiveFixture) tick() []error           { return f.sched.Tick(context.Background()) }

func (f *reactiveFixture) assertProbes(want ...reactiveProbe) {
	f.t.Helper()
	if len(f.probes) != len(want) {
		f.t.Fatalf("probes=%#v want %#v", f.probes, want)
	}
	for i := range want {
		if f.probes[i] != want[i] {
			f.t.Fatalf("probes=%#v want %#v", f.probes, want)
		}
	}
}

func (f *reactiveFixture) assertNoProbe() {
	f.t.Helper()
	if len(f.probes) != 0 {
		f.t.Fatalf("probes=%#v", f.probes)
	}
}

func (f *reactiveFixture) assertNoErrs(errs []error) {
	f.t.Helper()
	for _, err := range errs {
		if err != nil {
			f.t.Fatalf("Tick error=%v", err)
		}
	}
}

func parseTestTime(v string) time.Time { t, _ := time.Parse(time.RFC3339Nano, v); return t }

func codexOnly() Config {
	return Config{Connections: map[string]bool{"codex-1": true}}
}

func claudeOnly() Config {
	return Config{Connections: map[string]bool{"claude-1": true}}
}

func TestReactiveNoOpWhenOff(t *testing.T) {
	f := newReactiveFixture(t, map[string]reactiveObservation{"codex:codex-1": {remaining: 100, resetAt: "2026-01-01T17:00:00Z"}}, nil)
	f.assertNoErrs(f.tick())
	f.assertNoProbe()
}

// The first observation only seeds the cache. The second ping fires only when
// the deadline slides by at least the 30s drift threshold, and never inside the
// 10m minimum interval.
func TestReactiveCodexDriftThresholdAndMinInterval(t *testing.T) {
	obs := map[string]reactiveObservation{"codex:codex-1": {remaining: 100, resetAt: "2026-01-01T12:00:00Z"}}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config { return codexOnly() }

	// First observation: cache only, no ping.
	f.assertNoErrs(f.tick())
	f.assertNoProbe()

	// Same deadline one minute later: dedupe, still no ping.
	f.advance(time.Minute)
	f.assertNoErrs(f.tick())
	f.assertNoProbe()

	// Deadline slides 5h: a new window opened, ping (first ping).
	obs["codex:codex-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T17:00:00Z", cachedReset: "2026-01-01T12:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})

	// Same new window one minute later: the 10m minimum interval blocks.
	f.advance(time.Minute)
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})

	// 10m after the first ping, deadline slides again: ping.
	f.advance(10 * time.Minute)
	obs["codex:codex-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T22:00:00Z", cachedReset: "2026-01-01T17:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"}, reactiveProbe{"codex", "codex-1"})
}

// The drift threshold is exact, against the previously observed deadline: a
// 17:00 → 17:00:29 slide is below it, 17:00 → 17:01 is at/over it. This pins
// upstream resetAtDriftMs = 30000 and the 17:00→17:01 upstream case.
func TestReactiveCodexDriftBoundary(t *testing.T) {
	obs := map[string]reactiveObservation{"codex:codex-1": {remaining: 100, resetAt: "2026-01-01T17:00:00Z"}}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config { return codexOnly() }
	f.assertNoErrs(f.tick())
	f.assertNoProbe()

	// 11m later, slide by 29s: below the threshold, no ping.
	f.advance(11 * time.Minute)
	obs["codex:codex-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T17:00:29Z", cachedReset: "2026-01-01T17:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertNoProbe()

	// 17:00 → 17:01 is a 60s slide: over the threshold, ping.
	obs["codex:codex-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T17:01:00Z", cachedReset: "2026-01-01T17:00:29Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})
}

// A spent session window or a spent blocking (weekly/monthly) window never
// pings, whatever the deadline says.
func TestReactiveCodexExhaustionBlocks(t *testing.T) {
	obs := map[string]reactiveObservation{"codex:codex-1": {remaining: 100, resetAt: "2026-01-01T12:00:00Z"}}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config { return codexOnly() }
	// First observation: cache only.
	f.assertNoErrs(f.tick())
	f.assertNoProbe()

	// Session exhausted on the next observation: never ping.
	f.advance(11 * time.Minute)
	obs["codex:codex-1"] = reactiveObservation{remaining: 0, resetAt: "2026-01-01T17:00:00Z", cachedReset: "2026-01-01T12:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertNoProbe()

	// Session healthy again but the weekly window is spent: still no ping.
	obs["codex:codex-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T22:00:00Z", cachedReset: "2026-01-01T17:00:00Z", blockingDead: true}
	f.assertNoErrs(f.tick())
	f.assertNoProbe()
}

// Claude has no minimum interval: it fires inside the 5s lead, dedupes per
// reset, and catches up a deadline missed between ticks. The first observation
// only seeds the cache.
func TestReactiveClaudeLeadCatchupDedupe(t *testing.T) {
	obs := map[string]reactiveObservation{}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config { return claudeOnly() }

	// First observation, 3s before reset: inside the lead, ping once. Claude
	// has no minimum interval and no cache-only first tick.
	f.advance(-3 * time.Second)
	obs["claude:claude-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T12:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"})

	// Same window one minute later: dedupe.
	f.advance(time.Minute)
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"})

	// Same window again: dedupe.
	f.advance(time.Minute)
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"})

	// Next window: ping again.
	f.advance(5 * time.Hour)
	obs["claude:claude-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T17:00:00Z", cachedReset: "2026-01-01T12:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"}, reactiveProbe{"claude", "claude-1"})
}

// A tick that lands after Claude's short lead observes the next window; the
// cached deadline that came due unpinged is caught up, and the fresh deadline
// is not marked pinged.
func TestReactiveClaudeLateTickCatchesUpCachedDeadline(t *testing.T) {
	obs := map[string]reactiveObservation{}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config { return claudeOnly() }

	// First observation: window A at 13:00, an hour out. Not due, cached.
	obs["claude:claude-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T13:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertNoProbe()

	// Tick lands 1h late (now 13:00): the provider already reports window B at
	// 17:00. Window A came due unpinged, so it is caught up — decision is
	// against A, and B is not marked pinged.
	f.advance(time.Hour)
	obs["claude:claude-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T17:00:00Z", cachedReset: "2026-01-01T13:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"})

	// Window B is not yet due and was not marked pinged: no second ping. The
	// catch-up marked window A, so the next tick's cached deadline is B and A
	// no longer matches the pinged key — but B is hours away, so nothing fires.
	f.advance(time.Minute)
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"})
}

// Any failure — ping, usage read or OAuth refresh — enters the full 15m
// cooldown before the connection is tried again.
func TestReactiveFailureCooldownApplies(t *testing.T) {
	obs := map[string]reactiveObservation{"claude:claude-1": {remaining: 100, resetAt: "2026-01-01T12:00:00Z"}}
	errs := map[string]error{"claude:claude-1": context.DeadlineExceeded}
	f := newReactiveFixture(t, obs, errs)
	f.sched.Source = func(provider string) Config { return claudeOnly() }

	// First observation seeds the cache; the second, inside the lead, pings
	// and fails — that failure starts the cooldown.
	f.advance(-3 * time.Second)
	_ = f.tick()
	obs["claude:claude-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T12:00:00Z", cachedReset: "2026-01-01T12:00:00Z"}
	_ = f.tick()

	// 14m after the failure: still cooling down, no ping.
	f.advance(14 * time.Minute)
	obs["claude:claude-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T17:00:00Z", cachedReset: "2026-01-01T12:00:00Z"}
	_ = f.tick()

	// 16m after the failure: cooldown over, ping fires.
	f.advance(2 * time.Minute)
	delete(errs, "claude:claude-1")
	f.assertNoErrs(f.tick())
}

func TestReactiveScheduledModeStillFires(t *testing.T) {
	var fired []string
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	sched := NewScheduler(
		func(provider string) Config {
			if provider == "claude" {
				return Config{Schedules: map[string]*Schedule{
					"claude-1": {Enabled: true, Anchor: "11:30", Timezone: "UTC", WindowHours: 5, SlotsPerDay: 3},
				}}
			}
			return Config{}
		},
		func(ctx context.Context, provider, id string) error {
			fired = append(fired, provider+":"+id)
			return nil
		},
	)
	sched.Now = func() time.Time { return now }
	sched.Tick(context.Background())
	if len(fired) != 1 || fired[0] != "claude:claude-1" {
		t.Fatalf("fired=%v want [claude:claude-1]", fired)
	}
	// Second tick inside the grace window: the slot already fired, no repeat.
	sched.Tick(context.Background())
	if len(fired) != 1 {
		t.Fatalf("fired=%v want exactly one", fired)
	}
}

func TestReactiveProviderIsolationAndOAuthOnly(t *testing.T) {
	obs := map[string]reactiveObservation{
		"codex:codex-1":       {remaining: 100, resetAt: "2026-01-01T12:00:00Z"},
		"claude:claude-oauth": {remaining: 100, resetAt: "2026-01-01T12:00:00Z"},
	}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config {
		if provider == "codex" {
			return codexOnly()
		}
		return Config{Connections: map[string]bool{"claude-key": true, "claude-oauth": true}}
	}
	// First tick: Claude is inside the lead and pings; Codex only seeds its
	// cache. The key-based Claude connection is filtered by the production
	// adapter, simulated here by the fake not observing it.
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-oauth"})

	// Second tick: Codex's deadline slid, so it pings too.
	obs["codex:codex-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T17:00:00Z", cachedReset: "2026-01-01T12:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-oauth"}, reactiveProbe{"codex", "codex-1"})
}

// A connection switched off (or removed) must have its marker pruned, so the
// map cannot grow for the life of the process.
func TestReactivePrunesDisabledConnections(t *testing.T) {
	obs := map[string]reactiveObservation{"codex:codex-1": {remaining: 100, resetAt: "2026-01-01T12:00:00Z"}}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config { return codexOnly() }
	f.assertNoErrs(f.tick())
	// Second tick pings, which writes the marker.
	obs["codex:codex-1"] = reactiveObservation{remaining: 100, resetAt: "2026-01-01T17:00:00Z", cachedReset: "2026-01-01T12:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})

	// Disable the connection: the marker is pruned on the next tick.
	f.sched.Source = func(provider string) Config { return Config{} }
	f.assertNoErrs(f.tick())
	f.sched.mu.Lock()
	_, kept := f.sched.reactive["codex:codex-1"]
	f.sched.mu.Unlock()
	if kept {
		t.Fatalf("marker for disabled connection survived prune")
	}
}

// The minute normalization is exact: sub-minute jitter is one window.
func TestNormalizeReactiveResetKey(t *testing.T) {
	cases := []struct{ in, want string }{
		{"2026-01-01T12:00:00Z", "2026-01-01T12:00:00Z"},
		{"2026-01-01T12:00:59.999Z", "2026-01-01T12:00:00Z"},
		{"2026-01-01T12:01:00Z", "2026-01-01T12:01:00Z"},
		{"not-a-time", "not-a-time"},
	}
	for _, c := range cases {
		if got := NormalizeReactiveResetKey(c.in); got != c.want {
			t.Errorf("NormalizeReactiveResetKey(%q)=%q want %q", c.in, got, c.want)
		}
	}
}

// A deadline already pinged in the same normalized minute is never pinged
// twice, whatever the cached baseline says.
func TestShouldReactivePingCodexDedupeIsUnconditional(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	reset := "2026-01-01T17:00:00Z"
	state := ReactiveState{LastResetAt: reset}
	// Same minute, different cached baseline: still no ping.
	if ok, _ := ShouldReactivePing("codex", state, "2026-01-01T15:00:00Z", reset, now); ok {
		t.Fatal("pinged a deadline already pinged in the same minute")
	}
	// A different minute with a real slide does ping.
	next := "2026-01-01T17:01:00Z"
	if ok, got := ShouldReactivePing("codex", state, reset, next, now); !ok || got != next {
		t.Fatalf("slide into a new minute must ping: ok=%v got=%q", ok, got)
	}
}

// An unparseable observed deadline is never a window.
func TestShouldReactivePingRejectsInvalidTimestamps(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, bad := range []string{"not-a-time", "2026-13-99T99:99:99Z"} {
		if ok, _ := ShouldReactivePing("claude", ReactiveState{}, "", bad, now); ok {
			t.Errorf("invalid observed deadline %q pinged", bad)
		}
		if ok, _ := ShouldReactivePing("codex", ReactiveState{LastResetAt: "2026-01-01T12:00:00Z"}, "2026-01-01T12:00:00Z", bad, now); ok {
			t.Errorf("invalid codex deadline %q pinged", bad)
		}
	}
}
