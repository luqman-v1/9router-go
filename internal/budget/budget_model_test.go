package budget

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// modelSpendMap is a fake ModelReader: the ledger is a map keyed by
// "rawKey|model spelling". A model the map does not name reads as zero
// spend, the same answer a fresh model gets from the real ledger.
type modelSpendMap map[string]Spend

func (m modelSpendMap) SpendForModelSince(_ context.Context, rawKey string, models []string, _ string) (Spend, error) {
	if s, ok := m[rawKey+"|"+strings.Join(models, ",")]; ok {
		return s, nil
	}
	return Spend{}, nil
}

type errModelReader struct{}

func (errModelReader) SpendForModelSince(context.Context, string, []string, string) (Spend, error) {
	return Spend{}, errors.New("ledger down")
}

// TestCheckModelRefusesAtCeiling pins the per-model budget's verdict
// (issue #2718): a model whose measured spend has reached its ceiling refuses
// the request with the cost axis, the same shape the key and tag budgets'
// refusals carry.
func TestCheckModelRefusesAtCeiling(t *testing.T) {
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
			reader := modelSpendMap{"sk-k|claude-opus-5,anthropic/claude-opus-5": tc.spend}
			d := CheckModel(context.Background(), reader, "sk-k",
				[]string{"claude-opus-5", "anthropic/claude-opus-5"}, limits, now)
			if d.Refuse != tc.refuse {
				t.Fatalf("Refuse = %v, want %v (spend %d)", d.Refuse, tc.refuse, tc.spend.Micros)
			}
			if tc.refuse && d.Axis != "cost" {
				t.Fatalf("Axis = %q, want cost", d.Axis)
			}
		})
	}
}

// TestCheckModelResolvesTheSameWindow pins that the model read is bounded by
// the same budgetPeriod window the key and tag reads use — the floor the
// engine resolved travels to the ledger read untouched.
func TestCheckModelResolvesTheSameWindow(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	capture := &modelSinceCapture{inner: modelSpendMap{}}
	CheckModel(context.Background(), capture, "sk-k", []string{"m"}, Limits{LimitMicros: 1, Period: PeriodMonthly}, now)
	w := ResolveWindow(PeriodMonthly, now)
	if capture.since != w.Since {
		t.Fatalf("since = %q, want the monthly window floor %q", capture.since, w.Since)
	}
}

type modelSinceCapture struct {
	inner ModelReader
	since string
}

func (c *modelSinceCapture) SpendForModelSince(ctx context.Context, rawKey string, models []string, since string) (Spend, error) {
	c.since = since
	return c.inner.SpendForModelSince(ctx, rawKey, models, since)
}

// TestCheckModelFailsOpenOnReadError pins the fail-open rule every budget
// axis runs: a storage blip must not lock a key out of a model it has always
// been able to call.
func TestCheckModelFailsOpenOnReadError(t *testing.T) {
	d := CheckModel(context.Background(), errModelReader{}, "sk-k",
		[]string{"m"}, Limits{LimitMicros: 1, Period: PeriodTotal, HardCutoff: true}, time.Now())
	if d.Refuse {
		t.Fatal("a failed ledger read must fail open, not refuse")
	}
}

// TestCheckModelInertWithoutAScope pins the short-circuits: no reader, no
// model spellings, an unarmed budget or an empty key is one cheap call with
// no ledger read at all.
func TestCheckModelInertWithoutAScope(t *testing.T) {
	now := time.Now()
	limits := Limits{LimitMicros: 1_000_000, Period: PeriodMonthly, HardCutoff: true}
	if d := CheckModel(context.Background(), nil, "sk-k", []string{"m"}, limits, now); d.Refuse {
		t.Fatal("nil reader must be inert")
	}
	if d := CheckModel(context.Background(), modelSpendMap{}, "sk-k", nil, limits, now); d.Refuse {
		t.Fatal("no model spellings must be inert")
	}
	if d := CheckModel(context.Background(), modelSpendMap{}, "", []string{"m"}, limits, now); d.Refuse {
		t.Fatal("empty key must be inert")
	}
	if d := CheckModel(context.Background(), modelSpendMap{}, "sk-k", []string{"m"}, Limits{}, now); d.Refuse {
		t.Fatal("unarmed limits must be inert")
	}
}
