package budget

import (
	"context"
	"testing"
	"time"
)

// The in-flight reservation hold (#2720, LiteLLM budget reservation): before
// dispatch a request holds its estimated cost against every budget dimension
// it is measured under, and the hold releases when the turn ends. These tests
// pin the registry's lifecycle and the rule the checks enforce: a hold counts
// toward the measured spend, so a request arriving while other requests are in
// flight sees their estimated cost and not just the ledger's settled rows.

func TestReservationHoldLifecycle(t *testing.T) {
	dim := KeyDim("sk-rlc...0001")

	if got := HeldMicros(dim); got != 0 {
		t.Fatalf("fresh registry held %d, want 0", got)
	}

	id := Reserve([]string{dim}, 250_000)
	if id == 0 {
		t.Fatal("Reserve returned no id")
	}
	if got := HeldMicros(dim); got != 250_000 {
		t.Fatalf("after Reserve held %d, want 250000", got)
	}

	// Settle is replace-by-release: the actual cost reaches the ledger through
	// the usage row, so the hold simply goes away. A second settle of the same
	// id is a no-op, which is what makes the handler's defer backstop safe
	// beside an explicit settle.
	if got := Settle(id); got != 250_000 {
		t.Fatalf("Settle returned %d, want the held 250000", got)
	}
	if got := HeldMicros(dim); got != 0 {
		t.Fatalf("after Settle held %d, want 0", got)
	}
	if got := Settle(id); got != 0 {
		t.Fatalf("double Settle returned %d, want 0", got)
	}

	// A hold of nothing reserves nothing.
	if id := Reserve([]string{dim}, 0); id != 0 {
		t.Fatalf("Reserve of 0 returned id %d, want 0", id)
	}
	if id := Reserve(nil, 250_000); id != 0 {
		t.Fatalf("Reserve with no dimensions returned id %d, want 0", id)
	}
}

func TestReservationHoldsAreIsolatedPerDimension(t *testing.T) {
	key := KeyDim("sk-rid...0001")
	tag := TagDim("sk-rid...0001", "team-a")

	id := Reserve([]string{key, tag}, 100_000)
	defer Settle(id)

	other := KeyDim("sk-rid...0002")
	if got := HeldMicros(other); got != 0 {
		t.Fatalf("a different key held %d, want 0", got)
	}
	if got := HeldMicros(tag); got != 100_000 {
		t.Fatalf("tag dim held %d, want 100000", got)
	}
}

func TestCheckCountsInFlightHolds(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	raw := "sk-rch...0001"
	dim := KeyDim(raw)
	limits := Limits{LimitMicros: 1_000_000, Period: PeriodMonthly, HardCutoff: true}

	// The ledger holds 0.40 spent. A request in flight holds 0.70 more: the
	// next request must be refused even though the ledger alone would admit.
	r := &stubReader{spend: Spend{Micros: 400_000}}
	id := Reserve([]string{dim}, 700_000)
	if d := Check(context.Background(), r, raw, limits, now); !d.Refuse {
		t.Fatalf("spend+hold over a hard ceiling must refuse, got %+v", d)
	}
	if got := r.calls; got != 1 {
		t.Fatalf("reader called %d times, want 1", got)
	}
	Settle(id)
	if d := Check(context.Background(), r, raw, limits, now); d.Refuse {
		t.Fatalf("after the hold settles the request must be admitted, got %+v", d)
	}

	// A soft ceiling never refuses, holds included: budgets stay soft unless
	// hardCutoff is set.
	soft := Limits{LimitMicros: 1_000_000, Period: PeriodMonthly}
	id = Reserve([]string{dim}, 900_000)
	softD := Check(context.Background(), r, raw, soft, now)
	if softD.Refuse {
		t.Fatalf("soft budget must never refuse, got %+v", softD)
	}
	if !softD.Alerting {
		t.Fatalf("spend+hold past the alert threshold must alert, got %+v", softD)
	}
	Settle(id)

	// A hold on another key's dimension does not move this key's verdict.
	other := Reserve([]string{KeyDim("sk-rch...0002")}, 900_000)
	defer Settle(other)
	if d := Check(context.Background(), r, raw, limits, now); d.Refuse {
		t.Fatalf("another key's hold must not refuse this key, got %+v", d)
	}
}

func TestCheckTagAndCheckModelCountTheirHolds(t *testing.T) {
	now := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	raw := "sk-rtm...0001"
	limits := Limits{LimitMicros: 1_000_000, Period: PeriodMonthly, HardCutoff: true}

	// Tag dimension: the hold rides the tag dim, not the bare key dim.
	tagReader := tagSpendMap{raw + "|team-a": {Micros: 500_000}}
	tagHold := Reserve([]string{TagDim(raw, "team-a")}, 600_000)
	if d := CheckTag(context.Background(), tagReader, raw, "team-a", limits, now); !d.Refuse {
		t.Fatalf("tag spend+hold over a hard ceiling must refuse, got %+v", d)
	}
	Settle(tagHold)

	// Model dimension: the hold rides the model dim, and the hold site records
	// it under the same canonical spelling list the gate reads.
	modelReader := modelSpendMap{raw + "|deepseek-chat,deepseek/deepseek-chat": {Micros: 500_000}}
	spellings := []string{"deepseek-chat", "deepseek/deepseek-chat"}
	modelHold := Reserve([]string{ModelDim(raw, spellings)}, 600_000)
	if d := CheckModel(context.Background(), modelReader, raw, spellings, limits, now); !d.Refuse {
		t.Fatalf("model spend+hold over a hard ceiling must refuse, got %+v", d)
	}
	// The same hold recorded once must not double-count through a second
	// spelling order: the dim is canonical, not order-sensitive.
	if got := HeldMicros(ModelDim(raw, []string{"deepseek/deepseek-chat", "deepseek-chat"})); got != 600_000 {
		t.Fatalf("reordered spelling dim held %d, want the same 600000", got)
	}
	Settle(modelHold)
}
