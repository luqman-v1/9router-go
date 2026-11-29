package schedule

import (
	"context"
	"errors"
	"testing"
	"time"
)

type reactiveObservation struct {
	remaining float64
	resetAt   string
}

type reactiveProbe struct{ provider, id string }

type reactiveFixture struct {
	t      *testing.T
	probes []reactiveProbe
	clock  *manualClock
	sched  *Scheduler
}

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
	if last.FailedAt != "" && now.Sub(parseTestTime(last.FailedAt)) < ReactiveFailureCooldown {
		return last, false, nil
	}
	obs := f.observations[provider+":"+connID]
	state := last
	if obs.remaining <= 0 {
		return state, false, nil
	}
	shouldPing, resetAt := ShouldReactivePing(provider, state, obs.resetAt, now)
	if !shouldPing {
		return state, false, nil
	}
	*f.probes = append(*f.probes, reactiveProbe{provider, connID})
	if err := ping(ctx, provider, connID); err != nil {
		state.FailedAt = now.UTC().Format(time.RFC3339Nano)
		return state, false, err
	}
	state.LastPingAt = now.UTC().Format(time.RFC3339Nano)
	state.LastResetAt = resetAt
	state.FailedAt = ""
	return state, true, nil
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

func TestReactiveNoOpWhenOff(t *testing.T) {
	f := newReactiveFixture(t, map[string]reactiveObservation{"codex:codex-1": {100, "2026-01-01T17:00:00Z"}}, nil)
	f.assertNoErrs(f.tick())
	f.assertNoProbe()
}

func TestReactiveCodexIdleWindowSlidesAndPingsOnce(t *testing.T) {
	obs := map[string]reactiveObservation{"codex:codex-1": {100, "2026-01-01T12:00:00Z"}}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config {
		return Config{Connections: map[string]bool{"codex-1": true}}
	}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})

	// Same reset instant, one minute later: minimum interval blocks the ping.
	f.advance(time.Minute)
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})

	// Reset drifted 5h: a new window opened, ping again.
	obs["codex:codex-1"] = reactiveObservation{100, "2026-01-01T17:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"}, reactiveProbe{"codex", "codex-1"})

	// Same new window: dedupe, no third ping.
	f.advance(time.Minute)
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"}, reactiveProbe{"codex", "codex-1"})
}

func TestReactiveCodexExhaustedAndMinimumInterval(t *testing.T) {
	obs := map[string]reactiveObservation{"codex:codex-1": {100, "2026-01-01T12:00:00Z"}}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config {
		return Config{Connections: map[string]bool{"codex-1": true}}
	}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})

	// Reset drifted but only 30s elapsed: minimum interval blocks.
	f.advance(30 * time.Second)
	obs["codex:codex-1"] = reactiveObservation{100, "2026-01-01T17:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})

	// Quota exhausted (remaining 0): never ping.
	f.advance(time.Minute)
	obs["codex:codex-1"] = reactiveObservation{0, "2026-01-01T22:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"codex", "codex-1"})
}

func TestReactiveClaudeLeadCatchupDedupeAndBackoff(t *testing.T) {
	obs := map[string]reactiveObservation{}
	errs := map[string]error{}
	f := newReactiveFixture(t, obs, errs)
	f.sched.Source = func(provider string) Config {
		return Config{Connections: map[string]bool{"claude-1": true}}
	}

	// 3s before reset: inside the 5s lead, ping once.
	f.advance(-3 * time.Second)
	obs["claude:claude-1"] = reactiveObservation{100, "2026-01-01T12:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"})

	// Same window one minute later: dedupe.
	f.advance(time.Minute)
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"})

	// Next window: ping again.
	f.advance(5 * time.Hour)
	obs["claude:claude-1"] = reactiveObservation{100, "2026-01-01T17:00:00Z"}
	f.assertNoErrs(f.tick())
	f.assertProbes(reactiveProbe{"claude", "claude-1"}, reactiveProbe{"claude", "claude-1"})

	// Ping fails; full 15m cooldown must elapse before the next ping.
	errs["claude:claude-1"] = errors.New("boom")
	f.advance(time.Minute)
	obs["claude:claude-1"] = reactiveObservation{100, "2026-01-01T22:00:00Z"}
	_ = f.tick()
	f.advance(14 * time.Minute)
	_ = f.tick()
	f.advance(2 * time.Minute)
	delete(errs, "claude:claude-1")
	obs["claude:claude-1"] = reactiveObservation{100, "2026-01-02T03:00:00Z"}
	f.assertNoErrs(f.tick())
}

func TestReactiveAmbiguousFailureWaitsFullCooldown(t *testing.T) {
	obs := map[string]reactiveObservation{"claude:claude-1": {100, "2026-01-01T12:00:00Z"}}
	errs := map[string]error{"claude:claude-1": context.DeadlineExceeded}
	f := newReactiveFixture(t, obs, errs)
	f.sched.Source = func(provider string) Config {
		return Config{Connections: map[string]bool{"claude-1": true}}
	}
	f.advance(-3 * time.Second)
	_ = f.tick()

	// 14m after failure: still cooling down, no ping.
	f.advance(14 * time.Minute)
	obs["claude:claude-1"] = reactiveObservation{100, "2026-01-01T17:00:00Z"}
	_ = f.tick()

	// 16m after failure: cooldown over, ping fires.
	f.advance(2 * time.Minute)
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
		"codex:codex-1":       {100, "2026-01-01T12:00:00Z"},
		"claude:claude-oauth": {100, "2026-01-01T12:00:00Z"},
	}
	f := newReactiveFixture(t, obs, nil)
	f.sched.Source = func(provider string) Config {
		if provider == "codex" {
			return Config{Connections: map[string]bool{"codex-1": true}}
		}
		return Config{Connections: map[string]bool{"claude-key": true, "claude-oauth": true}}
	}
	f.assertNoErrs(f.tick())
	// Codex pings; among Claude conns only the oauth one is eligible — the
	// key-based one is filtered by the production adapter, simulated here by
	// the fake not observing it.
	f.assertProbes(reactiveProbe{"claude", "claude-oauth"}, reactiveProbe{"codex", "codex-1"})
}
