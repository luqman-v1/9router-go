package budget

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"
)

func TestResolveTeamWindowInsideAnchoredWindow(t *testing.T) {
	// Reset 12h in the future: the window is the 1d ending at the reset.
	reset := time.Now().UTC().Add(12 * time.Hour)
	w, ok := ResolveTeamWindow("1d", reset.Format("2006-01-02T15:04:05.000Z"), time.Now().UTC())
	if !ok {
		t.Fatal("known duration and valid reset must resolve")
	}
	if w.ResetAt.IsZero() || !w.ResetAt.Equal(reset.Truncate(time.Millisecond)) {
		t.Fatalf("reset must stay anchored: %v vs %v", w.ResetAt, reset)
	}
	start, err := time.Parse(time.RFC3339, w.Since)
	if err != nil {
		t.Fatalf("parse since %q: %v", w.Since, err)
	}
	if d := w.ResetAt.Sub(start); d != 24*time.Hour {
		t.Fatalf("window must be exactly the duration, got %v", d)
	}
}

func TestResolveTeamWindowRollsWholeWindows(t *testing.T) {
	now := time.Now().UTC()
	// Reset 30h in the past on a 1d cadence: floor(30/24)+1 = 2 whole
	// windows forward, window start one duration before that.
	reset := now.Add(-30 * time.Hour)
	w, ok := ResolveTeamWindow("1d", reset.Format("2006-01-02T15:04:05.000Z"), now)
	if !ok {
		t.Fatal("resolve")
	}
	wantReset := reset.Add(48 * time.Hour)
	if !w.ResetAt.Equal(wantReset.Truncate(time.Millisecond)) {
		t.Fatalf("reset must advance by whole windows: %v vs %v", w.ResetAt, wantReset)
	}
	start, _ := time.Parse(time.RFC3339, w.Since)
	if !start.Equal(wantReset.Add(-24 * time.Hour).Truncate(time.Millisecond)) {
		t.Fatalf("window start must sit one duration before the reset: %v", start)
	}
}

func TestResolveTeamWindowFutureResetDoesNotRoll(t *testing.T) {
	// The floor rule: a reset minutes in the future must not roll — Go's
	// integer division truncates toward zero, which would round a future
	// reset up to a whole elapsed window.
	now := time.Now().UTC()
	reset := now.Add(-30 * time.Hour)
	// 30h past on a 7d cadence: floor(-... no: diff = +30h, floor(30/168)=0,
	// shift 1 → one window forward. The no-roll case is the FUTURE reset:
	future := now.Add(72 * time.Hour)
	w, ok := ResolveTeamWindow("7d", future.Format("2006-01-02T15:04:05.000Z"), now)
	if !ok {
		t.Fatal("resolve")
	}
	if !w.ResetAt.Equal(future.Truncate(time.Millisecond)) {
		t.Fatalf("future reset must not move: %v vs %v", w.ResetAt, future)
	}
	_ = reset
}

func TestResolveTeamWindowRejectsUnknownInputs(t *testing.T) {
	if _, ok := ResolveTeamWindow("2d", "2026-01-01T00:00:00.000Z", time.Now()); ok {
		t.Fatal("unknown duration must not resolve")
	}
	if _, ok := ResolveTeamWindow("1d", "not-a-time", time.Now()); ok {
		t.Fatal("invalid reset must not resolve")
	}
}

func TestUSDToMicros(t *testing.T) {
	cases := []struct {
		usd  float64
		want int64
	}{
		{0, 0},
		{-5, 0},
		{1, 1_000_000},
		{0.0000004, 0},          // rounds to zero
		{0.0000005, 1},          // half rounds up
		{25.999999, 25_999_999}, // truncation artefacts stay exact
	}
	for _, tc := range cases {
		if got := USDToMicros(tc.usd); got != tc.want {
			t.Errorf("USDToMicros(%v) = %d, want %d", tc.usd, got, tc.want)
		}
	}
	if got := USDToMicros(1e19); got != math.MaxInt64 {
		t.Errorf("absurd cap must saturate, got %d", got)
	}
}

type fakeTeamReader struct {
	spend    Spend
	err      error
	gotSince string
	gotUntil string
}

func (f *fakeTeamReader) SpendForTeamSince(_ context.Context, _, since, until string) (Spend, error) {
	f.gotSince, f.gotUntil = since, until
	return f.spend, f.err
}

func TestAssessTeam(t *testing.T) {
	limits := TeamLimits{LimitMicros: 10_000_000}
	w := Window{
		Since:   "2026-06-15T00:00:00.000Z",
		Until:   "2026-06-16T00:00:00.000Z",
		ResetAt: time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC),
	}

	// Under the cap: ok with full headroom, and the reader sees the window.
	reader := &fakeTeamReader{spend: Spend{Micros: 3_000_000}}
	a, err := AssessTeam(context.Background(), reader, "t1", limits, w)
	if err != nil {
		t.Fatalf("assess: %v", err)
	}
	if a.Status != StatusOK || a.Exceeded || a.RemainingMicros != 7_000_000 {
		t.Fatalf("under cap: %+v", a)
	}
	if reader.gotSince != w.Since || reader.gotUntil != w.Until {
		t.Fatalf("reader must see the window bounds: %q..%q", reader.gotSince, reader.gotUntil)
	}

	// At the cap: exhausted, headroom zero, not negative beyond it.
	reader = &fakeTeamReader{spend: Spend{Micros: 12_000_000}}
	a, err = AssessTeam(context.Background(), reader, "t1", limits, w)
	if err != nil {
		t.Fatalf("assess: %v", err)
	}
	if a.Status != StatusExhausted || !a.Exceeded || a.RemainingMicros != 0 {
		t.Fatalf("over cap: %+v", a)
	}

	// A read failure is an error, not a fake fresh window.
	reader = &fakeTeamReader{err: errors.New("ledger read failed")}
	if _, err := AssessTeam(context.Background(), reader, "t1", limits, w); err == nil {
		t.Fatal("read failure must be reported")
	}

	// Unarmed: no read at all, ok status.
	reader = &fakeTeamReader{}
	a, err = AssessTeam(context.Background(), reader, "t1", TeamLimits{}, w)
	if err != nil {
		t.Fatalf("unarmed: %v", err)
	}
	if a.Status != StatusOK || reader.gotSince != "" {
		t.Fatalf("unarmed must skip the read: %+v", a)
	}
}
