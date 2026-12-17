package budget

import (
	"context"
	"errors"
	"testing"
	"time"
)

// Per-provider spend budget (issue #2689). The engine is period-agnostic, so
// these tests pin the provider-side entry points against the same contract the
// per-key budget holds: refuse only on a hard cutoff, alert otherwise, integer
// micros everywhere, fail open on a read error.

// fakeProviderReader is a ProviderReader whose spend is scripted per test.
type fakeProviderReader struct {
	spend Spend
	err   error
	// since records the window floor the last read was issued with.
	since string
}

func (f *fakeProviderReader) SpendForProviderSince(_ context.Context, _, since string) (Spend, error) {
	f.since = since
	return f.spend, f.err
}

func TestCheckProviderRefusesOnlyOnHardCutoff(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	r := &fakeProviderReader{spend: Spend{Micros: 1000}}
	limits := Limits{LimitMicros: 1000, Period: PeriodDaily, HardCutoff: true}

	d := CheckProvider(context.Background(), r, "node-nara", limits, now)
	if !d.Refuse || d.Axis != "cost" {
		t.Fatalf("decision = %+v, want refuse on the cost axis", d)
	}
	if d.Spend.Micros != 1000 {
		t.Errorf("decision spend = %d, want 1000", d.Spend.Micros)
	}

	// The same spend under a soft ceiling is a warning, not a refusal.
	limits.HardCutoff = false
	d = CheckProvider(context.Background(), r, "node-nara", limits, now)
	if d.Refuse || !d.Alerting {
		t.Fatalf("soft-ceiling decision = %+v, want alerting without refusal", d)
	}
}

func TestCheckProviderAlertThresholdIsAPercentage(t *testing.T) {
	now := time.Now()
	r := &fakeProviderReader{spend: Spend{Micros: 500}}
	limits := Limits{LimitMicros: 1000, Period: PeriodMonthly, AlertPct: 50}

	d := CheckProvider(context.Background(), r, "node-nara", limits, now)
	if d.Refuse || !d.Alerting {
		t.Fatalf("spend at %d%% = %+v, want alerting", limits.AlertPct, d)
	}
	r.spend = Spend{Micros: 499}
	if d := CheckProvider(context.Background(), r, "node-nara", limits, now); d.Alerting || d.Refuse {
		t.Fatalf("spend under the threshold = %+v, want a plain pass", d)
	}
}

func TestCheckProviderResolvesTheWindowForTheRead(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	r := &fakeProviderReader{spend: Spend{Micros: 1}}
	limits := Limits{LimitMicros: 1000, Period: PeriodDaily}

	CheckProvider(context.Background(), r, "node-nara", limits, now)
	want := ResolveWindow(PeriodDaily, now).Since
	if r.since != want {
		t.Fatalf("read floor = %q, want the daily window floor %q", r.since, want)
	}

	// An empty period resolves to monthly, never to unbounded: a typo must not
	// disable the ceiling it was written for.
	limits.Period = ""
	CheckProvider(context.Background(), r, "node-nara", limits, now)
	if r.since != ResolveWindow(PeriodMonthly, now).Since {
		t.Fatalf("empty period floor = %q, want the monthly default", r.since)
	}
}

func TestCheckProviderFailsOpenOnAReadError(t *testing.T) {
	r := &fakeProviderReader{err: errors.New("db gone")}
	limits := Limits{LimitMicros: 1, Period: PeriodDaily, HardCutoff: true}

	d := CheckProvider(context.Background(), r, "node-nara", limits, time.Now())
	if d.Refuse || d.Alerting {
		t.Fatalf("failed read = %+v, want an empty decision that serves", d)
	}
}

func TestCheckProviderUnarmedCostsNoRead(t *testing.T) {
	r := &fakeProviderReader{}
	limits := Limits{Period: PeriodMonthly, AlertPct: 80}

	d := CheckProvider(context.Background(), r, "node-nara", limits, time.Now())
	if d.Refuse || d.Alerting {
		t.Fatalf("unarmed budget = %+v, want an empty decision", d)
	}
	if r.since != "" {
		t.Fatalf("unarmed budget read the ledger (floor %q), want no read at all", r.since)
	}
}

func TestAssessProviderMirrorsTheEnforcedDecision(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	r := &fakeProviderReader{spend: Spend{Micros: 600, Tokens: 400}}
	limits := Limits{LimitMicros: 1000, LimitTokens: 500, Period: PeriodWeekly, AlertPct: 50}

	a, err := AssessProvider(context.Background(), r, "node-nara", limits, now)
	if err != nil {
		t.Fatalf("AssessProvider: %v", err)
	}
	if a.Status != StatusApproaching {
		t.Errorf("status = %q, want %q", a.Status, StatusApproaching)
	}
	if a.Spend.Micros != 600 || a.Spend.Tokens != 400 {
		t.Errorf("spend = %+v, want the measured window", a.Spend)
	}
	if a.RemainingMicros != 400 || a.RemainingTokens != 100 {
		t.Errorf("remaining = %d/%d, want 400/100", a.RemainingMicros, a.RemainingTokens)
	}
	if a.ResetAt != ResolveWindow(PeriodWeekly, now).ResetAt.UTC().Format(time.RFC3339) {
		t.Errorf("resetAt = %q, want the weekly window roll", a.ResetAt)
	}

	// Exhausted reads as the state a hard cutoff enforces.
	r.spend = Spend{Micros: 1000}
	limits.HardCutoff = true
	a, err = AssessProvider(context.Background(), r, "node-nara", limits, now)
	if err != nil {
		t.Fatalf("AssessProvider: %v", err)
	}
	if a.Status != StatusExhausted || a.RemainingMicros != 0 {
		t.Errorf("exhausted assessment = %+v remaining %d, want exhausted/0", a.Status, a.RemainingMicros)
	}
}

func TestAssessProviderReportsAReadFailure(t *testing.T) {
	r := &fakeProviderReader{err: errors.New("db gone")}
	limits := Limits{LimitMicros: 1000, Period: PeriodDaily}

	if _, err := AssessProvider(context.Background(), r, "node-nara", limits, time.Now()); err == nil {
		t.Fatal("a failed spend read was swallowed; the operator would see a fresh window")
	}
}
