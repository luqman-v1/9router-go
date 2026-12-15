package healthz

import (
	"testing"
	"time"
)

func resetStallForTest() {
	stallMu.Lock()
	defer stallMu.Unlock()
	stallCount = 0
	stallMaxMs = 0
	stallPeakMs = 0
	lastSlowLagWarnAt = time.Time{}
}

func TestParseStallThresholdMs(t *testing.T) {
	cases := []struct {
		raw  string
		want int64
	}{
		{"", 5000},
		{"1000", 1000},
		{"0", 0},
		{" 250 ", 250},
		{"abc", 5000},
		{"-5", 5000},
	}
	for _, tc := range cases {
		if got := parseStallThresholdMs(tc.raw); got != tc.want {
			t.Errorf("parseStallThresholdMs(%q) = %d, want %d", tc.raw, got, tc.want)
		}
	}
}

func TestRecordTick(t *testing.T) {
	resetStallForTest()
	threshold := 5 * time.Second

	if _, stalled := recordTick(120*time.Millisecond, threshold); stalled {
		t.Error("a 120ms overshoot is not a stall")
	}
	if peak := SampleSlowLag(); peak != 120 {
		t.Errorf("SampleSlowLag() = %d, want 120 — the slow-lag threshold reads this", peak)
	}
	// The sample resets: a later healthy stretch must not inherit it.
	if peak := SampleSlowLag(); peak != 0 {
		t.Errorf("SampleSlowLag() after reset = %d, want 0", peak)
	}

	if _, stalled := recordTick(6*time.Second, threshold); !stalled {
		t.Error("a 6s overshoot past the 5s threshold is a stall")
	}
	snap := StallSnapshot()
	if snap.Count != 1 || snap.MaxMs != 6000 {
		t.Errorf("StallSnapshot() = %+v, want {Count:1 MaxMs:6000}", snap)
	}

	if _, stalled := recordTick(7*time.Second, threshold); !stalled {
		t.Error("a 7s overshoot is a second stall")
	}
	snap = StallSnapshot()
	if snap.Count != 2 || snap.MaxMs != 7000 {
		t.Errorf("StallSnapshot() = %+v, want {Count:2 MaxMs:7000}", snap)
	}

	// A healthy tick folds nothing in.
	recordTick(0, threshold)
	if snap := StallSnapshot(); snap.Count != 2 || snap.MaxMs != 7000 {
		t.Errorf("StallSnapshot() after a clean tick = %+v, want unchanged", snap)
	}
}

func TestObserveSlowLagRateLimits(t *testing.T) {
	resetStallForTest()
	// Nothing measured: no warning, whatever the clock says.
	if ObserveSlowLag(time.Now()) {
		t.Error("an idle recorder must not warn")
	}

	recordTick(500*time.Millisecond, 5*time.Second) // past the 200ms slow-lag bar
	now := time.Now()
	if !ObserveSlowLag(now) {
		t.Error("a 500ms overshoot must warn")
	}
	if ObserveSlowLag(now.Add(5 * time.Second)) {
		t.Error("the warning is rate-limited to one per 10s window")
	}
	if !ObserveSlowLag(now.Add(11 * time.Second)) {
		t.Error("a fresh window must warn again")
	}

	// Under the 200ms bar the warning never fires, even in a fresh window.
	resetStallForTest()
	recordTick(150*time.Millisecond, 5*time.Second)
	if ObserveSlowLag(now.Add(time.Minute)) {
		t.Error("150ms is under HEALTHZ_SLOW_LAG_MS and must not warn")
	}
}
