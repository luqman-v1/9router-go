package quota

import (
	"math"
	"testing"
	"time"
)

var burnReset = time.Date(2026, 12, 17, 23, 0, 0, 0, time.UTC)

// TestUpdateProducesRateFromMeasurableDrop pins the core estimator: a drop of
// at least MinRemainingDropPercent observed at least MinSampleAge after the
// baseline produces a fraction-per-hour rate carrying the resetAt it applies
// to and its observedAt (issue #2680, OmniRoute quotaBurnMetrics.ts).
func TestUpdateProducesRateFromMeasurableDrop(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	m := NewMetrics()

	if _, ok := m.Observe("k", 50, burnReset, base); ok {
		t.Fatal("the first observation is a baseline, not a rate")
	}

	rate, ok := m.Observe("k", 40, burnReset, base.Add(2*time.Hour))
	if !ok {
		t.Fatal("expected a rate from a 10pp drop over 2h")
	}
	// 10% of the window over 2 hours = 0.05 per hour.
	if math.Abs(rate.FractionPerHour-0.05) > 1e-9 {
		t.Errorf("FractionPerHour = %v, want 0.05", rate.FractionPerHour)
	}
	if !rate.ResetAt.Equal(burnReset) {
		t.Errorf("ResetAt = %v, want %v", rate.ResetAt, burnReset)
	}
	if !rate.ObservedAt.Equal(base.Add(2 * time.Hour)) {
		t.Errorf("ObservedAt = %v, want %v", rate.ObservedAt, base.Add(2*time.Hour))
	}
}

// TestUpdateAccumulatesSubNoiseDrops pins the accumulation rule: a drop
// smaller than MinRemainingDropPercent must not move the baseline, so the
// accumulated drift becomes measurable later instead of being discarded.
func TestUpdateAccumulatesSubNoiseDrops(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	m := NewMetrics()

	if _, ok := m.Observe("k", 50, burnReset, base); ok {
		t.Fatal("first observation must not produce a rate")
	}
	// 0.1pp after 5 minutes: below the 0.25pp floor.
	if _, ok := m.Observe("k", 49.9, burnReset, base.Add(5*time.Minute)); ok {
		t.Fatal("a sub-noise drop must not produce a rate")
	}
	obs, ok := m.observations["k"]
	if !ok {
		t.Fatal("observation missing")
	}
	if obs.ObservedAt != base {
		t.Errorf("baseline advanced to %v; sub-noise samples must keep the baseline", obs.ObservedAt)
	}
	if obs.RemainingPercentage != 50 {
		t.Errorf("baseline remaining = %v, want 50", obs.RemainingPercentage)
	}

	// 1pp total after one hour: measurable, measured from the untouched baseline.
	rate, ok := m.Observe("k", 49, burnReset, base.Add(time.Hour))
	if !ok {
		t.Fatal("expected a rate once the accumulated drop crosses the floor")
	}
	if math.Abs(rate.FractionPerHour-0.01) > 1e-9 {
		t.Errorf("FractionPerHour = %v, want 0.01 (1pp over 1h)", rate.FractionPerHour)
	}
}

// TestUpdateDropsYoungSamples pins the age floor: a measurable drop younger
// than MinSampleAge produces no rate and keeps the baseline.
func TestUpdateDropsYoungSamples(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	m := NewMetrics()

	m.Observe("k", 50, burnReset, base)
	if _, ok := m.Observe("k", 40, burnReset, base.Add(30*time.Second)); ok {
		t.Fatal("a drop younger than MinSampleAge must not produce a rate")
	}
	obs := m.observations["k"]
	if obs.ObservedAt != base || obs.RemainingPercentage != 50 {
		t.Errorf("baseline moved on a young sample: %+v", obs)
	}
}

// TestUpdateCapsFractionPerHour pins the 100/h cap.
func TestUpdateCapsFractionPerHour(t *testing.T) {
	prevAge := MinSampleAge
	MinSampleAge = time.Second
	t.Cleanup(func() { MinSampleAge = prevAge })

	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	m := NewMetrics()

	m.Observe("k", 90, burnReset, base)
	rate, ok := m.Observe("k", 40, burnReset, base.Add(15*time.Second))
	if !ok {
		t.Fatal("expected a rate")
	}
	// 50pp over 15s would be 120/h uncapped.
	if rate.FractionPerHour != MaxBurnFractionPerHour {
		t.Errorf("FractionPerHour = %v, want capped at %v", rate.FractionPerHour, MaxBurnFractionPerHour)
	}
}

// TestUpdateSmoothsWithPriorRate pins the EMA: a window with an existing rate
// blends the new sample 50/50 instead of jumping.
func TestUpdateSmoothsWithPriorRate(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	m := NewMetrics()

	m.Observe("k", 50, burnReset, base)
	first, ok := m.Observe("k", 40, burnReset, base.Add(2*time.Hour)) // 0.05/h
	if !ok || math.Abs(first.FractionPerHour-0.05) > 1e-9 {
		t.Fatalf("first rate = %v, want 0.05", first.FractionPerHour)
	}
	if _, ok := m.Observe("k", 30, burnReset, base.Add(4*time.Hour)); !ok {
		t.Fatal("expected a second rate")
	}
	// The third reading drops 20pp over the next 2h: sample 0.1/h blended
	// 50/50 with the prior 0.05/h.
	third, ok := m.Observe("k", 10, burnReset, base.Add(6*time.Hour)) // sample 0.1/h
	if !ok {
		t.Fatal("expected a third rate")
	}
	want := first.FractionPerHour*0.5 + 0.1*0.5
	if math.Abs(third.FractionPerHour-want) > 1e-9 {
		t.Errorf("FractionPerHour = %v, want %v (prior %.2f blended with sample 0.1)", third.FractionPerHour, want, first.FractionPerHour)
	}
}

// TestUpdateRebaselinesOnResetChange pins the window identity rule: a resetAt
// that moved beyond the ±60s skew tolerance starts a new baseline and drops
// the old rate instead of producing a negative or cross-window one.
func TestUpdateRebaselinesOnResetChange(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	newReset := burnReset.Add(24 * time.Hour)
	m := NewMetrics()

	m.Observe("k", 50, burnReset, base)
	if _, ok := m.Observe("k", 40, burnReset, base.Add(2*time.Hour)); !ok {
		t.Fatal("setup: expected a rate")
	}

	if _, ok := m.Observe("k", 30, newReset, base.Add(3*time.Hour)); ok {
		t.Fatal("a new window must not produce a rate off the old baseline")
	}
	obs := m.observations["k"]
	if obs.RemainingPercentage != 30 || !obs.ObservedAt.Equal(base.Add(3*time.Hour)) {
		t.Errorf("new window did not start a fresh baseline: %+v", obs)
	}
	if _, ok := m.rates["k"]; ok {
		t.Error("the old window's rate must be dropped on a reset change")
	}
}

// TestUpdateToleratesResetSkew pins the ±60s tolerance: jittered reset spellings
// of the same window keep measuring against the baseline.
func TestUpdateToleratesResetSkew(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	m := NewMetrics()

	m.Observe("k", 50, burnReset, base)
	rate, ok := m.Observe("k", 40, burnReset.Add(45*time.Second), base.Add(2*time.Hour))
	if !ok {
		t.Fatal("a ±45s reset jitter must read as the same window")
	}
	if math.Abs(rate.FractionPerHour-0.05) > 1e-9 {
		t.Errorf("FractionPerHour = %v, want 0.05", rate.FractionPerHour)
	}
}

// TestUpdateRebaselinesOnQuotaIncrease pins the refill rule: a same-window
// remaining increase above the noise floor is a correction, not negative burn.
func TestUpdateRebaselinesOnQuotaIncrease(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	m := NewMetrics()

	m.Observe("k", 50, burnReset, base)
	if _, ok := m.Observe("k", 40, burnReset, base.Add(2*time.Hour)); !ok {
		t.Fatal("setup: expected a rate")
	}

	if _, ok := m.Observe("k", 60, burnReset, base.Add(3*time.Hour)); ok {
		t.Fatal("a quota refill must not produce a rate")
	}
	obs := m.observations["k"]
	if obs.RemainingPercentage != 60 {
		t.Errorf("refill did not start a new baseline: %+v", obs)
	}
	if _, ok := m.rates["k"]; ok {
		t.Error("the refill must drop the pre-refill rate")
	}
}

// TestUpdateCarriesRateThroughSubNoiseSamples pins the carry-forward: once a
// rate exists, sub-noise samples keep serving it (same window) rather than
// blanking the forecast.
func TestUpdateCarriesRateThroughSubNoiseSamples(t *testing.T) {
	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	m := NewMetrics()

	m.Observe("k", 50, burnReset, base)
	prior, ok := m.Observe("k", 40, burnReset, base.Add(2*time.Hour))
	if !ok {
		t.Fatal("setup: expected a rate")
	}

	got, ok := m.Observe("k", 39.9, burnReset, base.Add(2*time.Hour+time.Minute))
	if !ok {
		t.Fatal("the prior rate must carry through a sub-noise sample")
	}
	if got != prior {
		t.Errorf("rate = %+v, want the prior %+v", got, prior)
	}
	obs := m.observations["k"]
	if obs.RemainingPercentage != 40 {
		t.Errorf("sub-noise sample moved the baseline: %+v", obs)
	}
}

// TestUpdateIgnoresUnusableReadings pins the input gate: non-finite remaining
// or an absent reset produces neither observation nor rate.
func TestUpdateIgnoresUnusableReadings(t *testing.T) {
	m := NewMetrics()

	if _, ok := m.Observe("k", math.NaN(), burnReset, time.Now()); ok {
		t.Error("NaN remaining must be ignored")
	}
	if _, ok := m.Observe("k", math.Inf(1), burnReset, time.Now()); ok {
		t.Error("Inf remaining must be ignored")
	}
	if _, ok := m.Observe("k", 50, time.Time{}, time.Now()); ok {
		t.Error("a zero resetAt must be ignored (OmniRoute skips unparseable resets)")
	}
	if _, ok := m.Observe("", 50, burnReset, time.Now()); ok {
		t.Error("an empty key must be ignored")
	}
	if len(m.observations) != 0 || len(m.rates) != 0 {
		t.Errorf("unusable readings left state behind: %+v %+v", m.observations, m.rates)
	}
}

// TestRatesForScopesByConnection pins the reader contract the dashboard
// merge relies on: keys are connection-scoped window names.
func TestRatesForScopesByConnection(t *testing.T) {
	Reset()
	t.Cleanup(Reset)

	base := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	Observe("conn-a/session", 50, burnReset, base)
	Observe("conn-a/session", 40, burnReset, base.Add(2*time.Hour))
	Observe("conn-b/session", 50, burnReset, base)

	rates := RatesFor("conn-a")
	if len(rates) != 1 {
		t.Fatalf("RatesFor(conn-a) = %d rows, want 1", len(rates))
	}
	if rate, ok := rates["session"]; !ok || rate.FractionPerHour <= 0 {
		t.Errorf("RatesFor(conn-a)[session] = %+v ok=%v, want a positive rate", rate, ok)
	}
	if got := RatesFor("conn-b"); len(got) != 0 {
		t.Errorf("RatesFor(conn-b) = %v, want empty (baseline only)", got)
	}
	if got := RatesFor("conn-c"); len(got) != 0 {
		t.Errorf("RatesFor(unknown) = %v, want empty", got)
	}
}

// TestSameResetBoundaries pins the ±60s window-identity predicate.
func TestSameResetBoundaries(t *testing.T) {
	at := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	if !SameReset(at, at.Add(60*time.Second)) {
		t.Error("exactly 60s apart must count as the same window")
	}
	if SameReset(at, at.Add(61*time.Second)) {
		t.Error("61s apart must count as a different window")
	}
	if SameReset(at, time.Time{}) || SameReset(time.Time{}, at) {
		t.Error("a zero reset never matches")
	}
}
