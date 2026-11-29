package schedule

import (
	"context"
	"sync"
	"time"
)

const (
	reactiveCodexDrift       = 5 * time.Minute
	reactiveCodexMinInterval = time.Minute
	reactiveClaudeLead       = 5 * time.Second
	// ReactiveFailureCooldown is how long a connection is left alone after a
	// ping failed, so an ambiguous acceptance is never retried immediately.
	ReactiveFailureCooldown = 15 * time.Minute
)

// ReactiveDeps is the scoped data and ping seam for opt-in reactive auto-ping.
type ReactiveDeps interface {
	ReactiveTick(ctx context.Context, provider, connID string, cfg Config, last ReactiveState, ping PingFunc) (ReactiveState, bool, error)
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

var reactiveProviders = []string{"claude", "codex"}

func (s *Scheduler) reactiveTick(ctx context.Context, now time.Time) []error {
	if s.Reactive == nil {
		return nil
	}
	if s.Ping == nil {
		return nil
	}
	var errs []error
	for _, provider := range reactiveProviders {
		cfg := Config{}
		if s.Source != nil {
			cfg = s.Source(provider)
		}
		if !hasEnabledReactiveConnection(cfg) {
			continue
		}
		for connID, on := range cfg.Connections {
			if !on {
				continue
			}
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
	return errs
}

func hasEnabledReactiveConnection(cfg Config) bool {
	for _, on := range cfg.Connections {
		if on {
			return true
		}
	}
	return false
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

// ShouldReactivePing reports whether one connection is due a reactive ping
// against the reset deadline it just observed, and which deadline it decided
// on. It is exported because the production adapter observes the quota window
// itself and needs the same decision the scheduler's fake seam uses.
func ShouldReactivePing(provider string, state ReactiveState, resetAt string, now time.Time) (bool, string) {
	if resetAt == "" {
		return false, ""
	}
	if state.LastPingAt != "" && now.Sub(parseReactiveTime(state.LastPingAt)) < reactiveCodexMinInterval {
		return false, ""
	}
	reset := parseReactiveTime(resetAt)
	if state.LastResetAt == resetAt {
		return false, ""
	}
	if provider == "codex" {
		if state.LastResetAt == "" {
			return true, resetAt
		}
		return reset.Sub(parseReactiveTime(state.LastResetAt)) >= reactiveCodexDrift, resetAt
	}
	if !now.Before(reset.Add(-reactiveClaudeLead)) {
		return true, resetAt
	}
	if state.LastResetAt != "" && now.After(reset) {
		return true, resetAt
	}
	return false, ""
}

func parseReactiveTime(v string) time.Time { t, _ := time.Parse(time.RFC3339Nano, v); return t }
