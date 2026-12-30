package schedule

import (
	"context"
	"sync"
	"time"
)

// Tick interval matches upstream QUOTA_AUTOPING_CONFIG.tickIntervalMs.
const DefaultTickInterval = time.Minute

// PingFunc fires one ping for a connection. The scheduler owns *when*; the
// caller owns *how*, because sending a provider-specific request is a much
// larger surface than deciding it is due and belongs next to the executors.
type PingFunc func(ctx context.Context, provider, connectionID string) error

// ConfigSource returns the current auto-ping configuration for one provider.
// It is read every tick rather than cached, so a schedule saved in the
// dashboard takes effect on the next tick without a restart.
type ConfigSource func(provider string) Config

// Scheduler fires connection pings at their configured wall-clock slots.
//
// One slot fires once. The dedupe key is the slot's own "<date>#<index>", not
// the wall clock, so a tick that lands twice inside the grace window cannot
// ping twice — and a restart inside the window still fires the slot that came
// due while the process was down, exactly once.
type Scheduler struct {
	Interval time.Duration
	Source   ConfigSource
	Ping     PingFunc
	Now      func() time.Time
	Reactive ReactiveDeps

	mu       sync.Mutex
	fired    map[string]time.Time
	reactive map[string]ReactiveState
	running  bool
}

const firedTTL = 48 * time.Hour

// NewScheduler builds a scheduler with the production tick interval.
func NewScheduler(source ConfigSource, ping PingFunc) *Scheduler {
	return &Scheduler{
		Interval: DefaultTickInterval,
		Source:   source,
		Ping:     ping,
		Now:      time.Now,
		fired:    map[string]time.Time{},
	}
}

func (s *Scheduler) Tick(ctx context.Context) []error {
	if s == nil || s.Source == nil || s.Reactive == nil && s.Ping == nil {
		return nil
	}
	now := s.now()

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return nil
	}
	s.running = true
	s.purgeFiredLocked(now)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.running = false
		s.mu.Unlock()
	}()

	var errs []error
	for _, provider := range Providers {
		cfg := s.Source(provider)
		for connID, sched := range cfg.Schedules {
			if sched == nil {
				continue
			}
			slot := sched.DueSlot(now)
			if slot == nil || s.Ping == nil {
				continue
			}
			key := provider + ":" + connID + ":" + slot.Key
			if s.claim(key, now) {
				continue
			}
			if err := s.Ping(WithPingModel(ctx, cfg.Model), provider, connID); err != nil {
				errs = append(errs, err)
			}
		}
	}
	errs = append(errs, s.reactiveTick(ctx)...)
	return errs
}

func (s *Scheduler) claim(key string, now time.Time) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if at, ok := s.fired[key]; ok && now.Sub(at) <= firedTTL {
		return true
	}
	s.fired[key] = now
	return false
}

func (s *Scheduler) purgeFiredLocked(now time.Time) {
	for k, at := range s.fired {
		if now.Sub(at) > firedTTL {
			delete(s.fired, k)
		}
	}
}

func (s *Scheduler) Run(ctx context.Context) {
	interval := s.Interval
	if interval <= 0 {
		interval = DefaultTickInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	s.Tick(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.Tick(ctx)
		}
	}
}

func (s *Scheduler) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}
