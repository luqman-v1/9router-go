package budget

import (
	"context"
	"errors"
	"testing"
	"time"
)

// tagSpendMap is a fake TagReader: the ledger is a map keyed by
// "rawKey|tag". A tag the map does not name reads as zero spend, the same
// answer a fresh tag gets from the real ledger.
type tagSpendMap map[string]Spend

func (m tagSpendMap) SpendForKeyTagSince(_ context.Context, rawKey, tag, _ string) (Spend, error) {
	if s, ok := m[rawKey+"|"+tag]; ok {
		return s, nil
	}
	return Spend{}, nil
}

// sinceCapture records the timestamp floor each read carried, so a test can
// pin the window the engine resolved without a database.
type sinceCapture struct {
	inner TagReader
	since string
}

func (c *sinceCapture) SpendForKeyTagSince(ctx context.Context, rawKey, tag, since string) (Spend, error) {
	c.since = since
	return c.inner.SpendForKeyTagSince(ctx, rawKey, tag, since)
}

type errTagReader struct{}

func (errTagReader) SpendForKeyTagSince(context.Context, string, string, string) (Spend, error) {
	return Spend{}, errors.New("ledger down")
}

// TestCheckTagRefusesAtCeiling pins the tag budget's verdict: a tag whose
// measured spend has reached its ceiling refuses the request with the cost
// axis, the same shape the key budget's refusal carries.
func TestCheckTagRefusesAtCeiling(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	limits := Limits{LimitMicros: 1_000_000, Period: PeriodMonthly, HardCutoff: true}
	for _, tc := range []struct {
		name   string
		spend  Spend
		refuse bool
	}{
		{"at_ceiling", Spend{Micros: 1_000_000}, true},
		{"over_ceiling", Spend{Micros: 2_500_000}, true},
		{"under_ceiling", Spend{Micros: 999_999}, false},
		{"no_spend", Spend{}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := tagSpendMap{"sk-k|team-a": tc.spend}
			d := CheckTag(context.Background(), reader, "sk-k", "team-a", limits, now)
			if d.Refuse != tc.refuse {
				t.Fatalf("Refuse = %v, want %v (spend %d)", d.Refuse, tc.refuse, tc.spend.Micros)
			}
			if tc.refuse && d.Axis != "cost" {
				t.Fatalf("Axis = %q, want cost", d.Axis)
			}
			if d.Spend.Micros != tc.spend.Micros {
				t.Fatalf("measured spend = %d, want %d", d.Spend.Micros, tc.spend.Micros)
			}
		})
	}
}

// TestCheckTagReadsTheTagWindow pins the window the tag read is bounded by:
// the same ResolveWindow output the key budget uses, so the budgetPeriod
// vocabulary means one thing across both.
func TestCheckTagReadsTheTagWindow(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	cap := &sinceCapture{inner: tagSpendMap{"sk-k|team-a": {Micros: 100}}}
	limits := Limits{LimitMicros: 1_000_000, Period: PeriodDaily, HardCutoff: true}
	CheckTag(context.Background(), cap, "sk-k", "team-a", limits, now)
	if want := ResolveWindow(PeriodDaily, now).Since; cap.since != want {
		t.Fatalf("tag read since = %q, want the daily window floor %q", cap.since, want)
	}
}

// TestCheckTagInertWithoutTagOrLimits pins the no-op shapes: an untagged
// request, an unarmed limit and a missing key all return an empty decision
// without a ledger read.
func TestCheckTagInertWithoutTagOrLimits(t *testing.T) {
	now := time.Now()
	armed := Limits{LimitMicros: 1_000_000, Period: PeriodTotal, HardCutoff: true}
	if d := CheckTag(context.Background(), tagSpendMap{}, "", "team-a", armed, now); d.Refuse || d.Alerting {
		t.Fatalf("untagged request refused: %+v", d)
	}
	if d := CheckTag(context.Background(), tagSpendMap{}, "sk-k", "team-a", Limits{}, now); d.Refuse || d.Alerting {
		t.Fatalf("unarmed limits refused: %+v", d)
	}
	if d := CheckTag(context.Background(), tagSpendMap{}, "", "team-a", armed, now); d.Refuse || d.Alerting {
		t.Fatalf("missing key refused: %+v", d)
	}
	if d := CheckTag(context.Background(), nil, "sk-k", "team-a", armed, now); d.Refuse || d.Alerting {
		t.Fatalf("nil reader refused: %+v", d)
	}
}

// TestCheckTagFailsOpenOnReadError pins the fail-open rule: a storage blip
// must not lock a tag's callers out of a service they have always been able
// to call. The ceiling is a spend cap, not an access grant.
func TestCheckTagFailsOpenOnReadError(t *testing.T) {
	now := time.Now()
	armed := Limits{LimitMicros: 1, Period: PeriodTotal, HardCutoff: true}
	d := CheckTag(context.Background(), errTagReader{}, "sk-k", "team-a", armed, now)
	if d.Refuse {
		t.Fatal("a failed ledger read must not refuse the request")
	}
}

// TestSpendForTagZeroWithoutInputs pins the SpendForTag guard: an empty tag
// or key measures nothing instead of matching a wildcard.
func TestSpendForTagZeroWithoutInputs(t *testing.T) {
	reader := tagSpendMap{"sk-k|team-a": {Micros: 5_000_000}}
	if s, _ := SpendForTag(context.Background(), reader, "sk-k", "", Window{}); s.Micros != 0 {
		t.Fatalf("empty tag measured %d micros, want 0", s.Micros)
	}
	if s, _ := SpendForTag(context.Background(), reader, "", "team-a", Window{}); s.Micros != 0 {
		t.Fatalf("empty key measured %d micros, want 0", s.Micros)
	}
}
