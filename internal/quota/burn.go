// Package quota estimates how fast each provider quota window is draining,
// from remaining-percentage telemetry alone (issue #2680, OmniRoute
// src/domain/quotaBurnMetrics.ts). A rate is the fraction of the window
// burned per hour, so a dashboard can show "at this rate you run out at
// ~HH:MM" instead of a static remaining percentage.
//
// The estimator keeps one baseline observation per window and folds each new
// reading into it: a reset change (beyond a ±60s skew tolerance) or a
// same-window quota increase starts a new baseline; tiny drops accumulate
// into the baseline until they become measurable instead of being discarded.
// State is process-local and never read back from the database, mirroring the
// header-quota store: a restart drops it until the next reading repaints it.
package quota

import (
	"math"
	"sync"
	"time"
)

const (
	// MinRemainingDropPercent is the smallest drop (percentage points) that
	// counts as measurable; smaller drops accumulate into the baseline.
	MinRemainingDropPercent = 0.25
	// MaxBurnFractionPerHour caps the rate: 1.0 burns the whole window per
	// hour, so 100 leaves headroom for pathological samples.
	MaxBurnFractionPerHour = 100
	// ResetSkewTolerance tolerates clock skew when deciding whether two
	// resetAt readings name the same window.
	ResetSkewTolerance = time.Minute
)

// MinSampleAge is how old a baseline must be before a rate is produced;
// younger samples only accumulate. A var so tests can shorten it (the
// MinAntigravityQuotaRefreshInterval pattern); it is 60s in OmniRoute.
var MinSampleAge = time.Minute

// Observation is the baseline a rate is measured from.
type Observation struct {
	RemainingPercentage float64
	ResetAt             time.Time
	ObservedAt          time.Time
}

// Rate is the burn estimate for one window: fraction of the window per hour,
// carrying the resetAt it applies to and the moment it was observed.
type Rate struct {
	FractionPerHour float64
	ResetAt         time.Time
	ObservedAt      time.Time
}

// SameReset reports whether two resetAt readings name the same window within
// the skew tolerance.
func SameReset(a, b time.Time) bool {
	if a.IsZero() || b.IsZero() {
		return false
	}
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return d <= ResetSkewTolerance
}

// Metrics is one estimator's state: the baseline observations and the rates
// derived from them, keyed by "<connectionID>/<window>".
type Metrics struct {
	mu           sync.Mutex
	observations map[string]Observation
	rates        map[string]Rate
}

// NewMetrics returns an empty estimator.
func NewMetrics() *Metrics {
	return &Metrics{
		observations: make(map[string]Observation),
		rates:        make(map[string]Rate),
	}
}

// Observe folds one telemetry reading for key into the estimator and returns
// the current rate for the window. It is the only write path; the constants
// above decide whether a reading produces a rate or only accumulates.
func (m *Metrics) Observe(key string, remainingPercentage float64, resetAt, now time.Time) (Rate, bool) {
	if key == "" || math.IsNaN(remainingPercentage) || math.IsInf(remainingPercentage, 0) || resetAt.IsZero() {
		return Rate{}, false
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.observations == nil {
		m.observations = make(map[string]Observation)
		m.rates = make(map[string]Rate)
	}

	baseline, hasBaseline := m.observations[key]
	prior, hasPrior := m.rates[key]

	// A reset change or quota increase starts a new baseline; tiny changes
	// are accumulated until they become measurable instead of being
	// discarded. A refill above the noise floor is a correction, not
	// negative burn, and drops the stale rate with the baseline.
	if !hasBaseline || !SameReset(baseline.ResetAt, resetAt) ||
		remainingPercentage > baseline.RemainingPercentage+MinRemainingDropPercent {
		m.observations[key] = Observation{
			RemainingPercentage: remainingPercentage,
			ResetAt:             resetAt,
			ObservedAt:          now,
		}
		delete(m.rates, key)
		return Rate{}, false
	}

	elapsed := now.Sub(baseline.ObservedAt)
	drop := baseline.RemainingPercentage - remainingPercentage
	if elapsed >= MinSampleAge && drop >= MinRemainingDropPercent {
		sample := drop / 100 / elapsed.Hours()
		if sample > MaxBurnFractionPerHour {
			sample = MaxBurnFractionPerHour
		}
		rate := sample
		if hasPrior && SameReset(prior.ResetAt, resetAt) {
			rate = prior.FractionPerHour*0.5 + sample*0.5
		}
		next := Rate{FractionPerHour: rate, ResetAt: resetAt, ObservedAt: now}
		m.rates[key] = next
		m.observations[key] = Observation{
			RemainingPercentage: remainingPercentage,
			ResetAt:             resetAt,
			ObservedAt:          now,
		}
		return next, true
	}

	// Sub-noise sample: keep the baseline (so drops accumulate) and carry the
	// prior rate forward for the same window.
	m.observations[key] = baseline
	if hasPrior && SameReset(prior.ResetAt, resetAt) {
		return prior, true
	}
	return Rate{}, false
}

// defaultMetrics backs the package-level tap API. Keyed by
// "<connectionID>/<window>"; bounded by the connection table, dropped on
// restart, like the header-quota store.
var defaultMetrics = NewMetrics()

// Observe records one reading under defaultMetrics. It is the one call the
// quota taps make (chat antigravity/codex refreshes, header-quota captures).
func Observe(key string, remainingPercentage float64, resetAt, now time.Time) (Rate, bool) {
	return defaultMetrics.Observe(key, remainingPercentage, resetAt, now)
}

// RatesFor returns the burn rates recorded for connectionID, keyed by window
// name. The map is a copy; callers cannot reach the estimator's state.
func RatesFor(connectionID string) map[string]Rate {
	prefix := connectionID + "/"
	defaultMetrics.mu.Lock()
	defer defaultMetrics.mu.Unlock()
	rates := make(map[string]Rate)
	for key, rate := range defaultMetrics.rates {
		if len(key) > len(prefix) && key[:len(prefix)] == prefix {
			rates[key[len(prefix):]] = rate
		}
	}
	return rates
}

// Reset drops every observation and rate (tests).
func Reset() {
	defaultMetrics.mu.Lock()
	defer defaultMetrics.mu.Unlock()
	defaultMetrics.observations = make(map[string]Observation)
	defaultMetrics.rates = make(map[string]Rate)
}
