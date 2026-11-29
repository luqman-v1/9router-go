package schedule

import (
	"context"
	"strings"
	"sync"
	"time"
)

// Reactive auto-ping ("On reset") constants. Values are the upstream
// QUOTA_AUTOPING_CONFIG numbers (decolua/9router src/shared/constants/config.js
// @ 5ae63d228); the per-provider divergence is named where it applies.
const (
	// reactiveCodexDrift is how far the reported reset deadline must slide
	// before Codex treats it as a new window (upstream resetAtDriftMs 30000).
	reactiveCodexDrift = 30 * time.Second
	// reactiveCodexMinInterval is the floor between two Codex pings
	// (upstream minPingIntervalMs 600000). Claude has no such floor upstream.
	reactiveCodexMinInterval = 10 * time.Minute
	// reactiveClaudeLead is how early Claude fires before the reset deadline
	// (upstream pingLeadMs 5000).
	reactiveClaudeLead = 5 * time.Second
	// reactiveRefreshAhead is how close to the cached deadline a Claude tick
	// must be before it refetches usage (upstream refreshAheadMs 300000).
	reactiveRefreshAhead = 5 * time.Minute
	// ReactiveFailureCooldown is how long a connection is left alone after a
	// ping, usage or OAuth refresh failure (upstream failureCooldownMs 900000).
	ReactiveFailureCooldown = 15 * time.Minute
)

// ReactiveDeps is the scoped data and ping seam for opt-in reactive auto-ping.
type ReactiveDeps interface {
	ReactiveTick(ctx context.Context, provider, connID string, cfg Config, last ReactiveState, ping PingFunc) (ReactiveState, bool, error)
}

// ReactiveObservationPruner is an optional seam: a ReactiveDeps that caches
// per-connection observations implements it so the scheduler can drop entries
// for connections that are no longer enabled, once per pass, against the full
// enabled set. Without it the cache is simply never pruned.
type ReactiveObservationPruner interface {
	PruneReactiveObservations(keep map[string]struct{})
}

// ReactiveState is the per-connection marker kept bounded in memory.
type ReactiveState struct {
	LastPingAt  string `json:"lastPingAt,omitempty"`
	LastResetAt string `json:"lastResetAt,omitempty"`
	FailedAt    string `json:"failedAt,omitempty"`
}

type manualClock struct {
	mu sync.Mutex
	t  time.Time
}

func newManualClock(t time.Time) *manualClock { return &manualClock{t: t} }
func (c *manualClock) Now() time.Time         { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *manualClock) Set(t time.Time)        { c.mu.Lock(); defer c.mu.Unlock(); c.t = t }

// reactiveProviders are the providers carrying a reactive auto-ping contract.
var reactiveProviders = []string{"claude", "codex"}

// reactiveTick runs one reactive pass over every opted-in connection.
func (s *Scheduler) reactiveTick(ctx context.Context) []error {
	if s.Reactive == nil || s.Ping == nil {
		return nil
	}
	keep := map[string]struct{}{}
	var errs []error
	for _, provider := range reactiveProviders {
		cfg := Config{}
		if s.Source != nil {
			cfg = s.Source(provider)
		}
		for connID, on := range cfg.Connections {
			if !on {
				continue
			}
			keep[provider+":"+connID] = struct{}{}
			last := s.reactiveState(provider, connID)
			state, pinged, err := s.Reactive.ReactiveTick(ctx, provider, connID, cfg, last, s.Ping)
			if err != nil {
				errs = append(errs, err)
			}
			if pinged || state != last {
				s.setReactiveState(provider, connID, state)
			}
		}
	}
	if p, ok := s.Reactive.(ReactiveObservationPruner); ok {
		p.PruneReactiveObservations(keep)
	}
	s.pruneReactiveState()
	return errs
}

// pruneReactiveState drops markers for connections that are no longer opted in,
// so a removed or disabled connection cannot grow the map for the process life.
func (s *Scheduler) pruneReactiveState() {
	keep := map[string]struct{}{}
	for _, provider := range reactiveProviders {
		cfg := Config{}
		if s.Source != nil {
			cfg = s.Source(provider)
		}
		for connID, on := range cfg.Connections {
			if on {
				keep[provider+":"+connID] = struct{}{}
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.reactive {
		if _, ok := keep[k]; !ok {
			delete(s.reactive, k)
		}
	}
}

func (s *Scheduler) reactiveState(provider, id string) ReactiveState {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reactive[provider+":"+id]
}

func (s *Scheduler) setReactiveState(provider, id string, state ReactiveState) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reactive == nil {
		s.reactive = map[string]ReactiveState{}
	}
	s.reactive[provider+":"+id] = state
}

// NormalizeReactiveResetKey rounds a reset deadline down to the minute, so a
// deadline that jitters by sub-minute amounts is one window, not two. Mirrors
// upstream normalizeResetKey. A value that does not parse is returned as-is.
func NormalizeReactiveResetKey(resetAt string) string {
	t, err := time.Parse(time.RFC3339Nano, resetAt)
	if err != nil {
		return resetAt
	}
	return t.Truncate(time.Minute).UTC().Format(time.RFC3339)
}

// ReactiveExhausted reports whether an observed window is spent. remaining is
// the percentage left; a non-positive value means exhausted.
func ReactiveExhausted(remaining float64) bool { return remaining <= 0 }

// ReactiveBlockingExhausted reports whether any non-session window is spent.
// names are the quota window names the provider reported; exhausted marks which
// of them are spent; sessionName is the window the reactive decision is made
// against (upstream quotaKey). Mirrors upstream hasExhaustedBlockingQuota.
func ReactiveBlockingExhausted(names []string, exhausted map[string]bool, sessionName string) bool {
	for _, name := range names {
		if name == sessionName || strings.Contains(strings.ToLower(name), "session") {
			continue
		}
		if exhausted[name] {
			return true
		}
	}
	return false
}

// ReactiveRefreshAhead reports whether a Claude tick is close enough to the
// cached deadline to be worth a usage refetch (upstream refreshAheadMs). The
// adapter uses it so a tick far from reset reuses the cached window instead of
// hitting the provider every minute.
func ReactiveRefreshAhead(cachedReset string, now time.Time) bool {
	if cachedReset == "" {
		return true
	}
	return now.After(parseReactiveTime(cachedReset).Add(-reactiveRefreshAhead))
}

// ShouldReactivePing reports whether one connection is due a reactive ping
// against the reset deadline it just observed, and which deadline it decided
// on. It is the whole reactive contract: the scheduler's fake seam and the
// production adapter both call it, so the decision cannot drift between them.
//
// resetAt is the deadline the provider reported this tick; cachedReset is the
// deadline the previous tick stored ("" when none); now is the tick time.
//
// The first observation of a connection only seeds the cache: with no observed
// deadline to compare against there is nothing to decide, so no ping fires.
func ShouldReactivePing(provider string, state ReactiveState, cachedReset, resetAt string, now time.Time) (bool, string) {
	if resetAt == "" {
		return false, ""
	}
	// A connection that failed recently is left alone for the whole cooldown,
	// whatever the window says.
	if state.FailedAt != "" && now.Sub(parseReactiveTime(state.FailedAt)) < ReactiveFailureCooldown {
		return false, ""
	}
	lastPingedKey := NormalizeReactiveResetKey(state.LastResetAt)
	resetKey := NormalizeReactiveResetKey(resetAt)

	if provider == "codex" {
		// First observation: cache only, never ping.
		if cachedReset == "" {
			return false, ""
		}
		// Codex pings only when the deadline slides: an idle window's deadline
		// moves forward every read, and that slide is the new window. The slide
		// is measured against the previously observed deadline, not the last
		// pinged one, so a window that drifted while a ping was suppressed still
		// counts as new. The minute-normalized key dedupes a sub-minute jitter.
		if lastPingedKey == resetKey && cachedReset == state.LastResetAt {
			return false, ""
		}
		if parseReactiveTime(resetAt).Sub(parseReactiveTime(cachedReset)) < reactiveCodexDrift {
			return false, ""
		}
		return sPing(resetAt, state, now, true)
	}

	// Claude: catch up a cached deadline that came due and was never pinged,
	// even when this tick already reports the next window. The fresh deadline
	// stays cached for later ticks; the caught-up one is what gets marked.
	if cachedReset != "" && lastPingedKey != NormalizeReactiveResetKey(cachedReset) &&
		!now.Before(parseReactiveTime(cachedReset).Add(-reactiveClaudeLead)) {
		return sPing(cachedReset, state, now, false)
	}
	if lastPingedKey == resetKey {
		return false, ""
	}
	if now.Before(parseReactiveTime(resetAt).Add(-reactiveClaudeLead)) {
		return false, ""
	}
	return sPing(resetAt, state, now, false)
}

// sPing applies the provider's minimum interval and returns the decision.
func sPing(resetAt string, state ReactiveState, now time.Time, minInterval bool) (bool, string) {
	if minInterval && state.LastPingAt != "" &&
		now.Sub(parseReactiveTime(state.LastPingAt)) < reactiveCodexMinInterval {
		return false, ""
	}
	return true, resetAt
}

func parseReactiveTime(v string) time.Time { t, _ := time.Parse(time.RFC3339Nano, v); return t }
