package dashboard

import (
	"testing"
)

// The grok usage parsers classify a subscription tier per billing record.
// Base recompiled `^(?i)(free|none|null)$` on every call (15,364 ns/op,
// 7,584 B/op, 92 allocs/op at c67da579); the fix precompiles it as
// freeTierRe. The benchmark tracks the speed win; the test below makes the
// allocation regression fails-on-base provable in CI.

func BenchmarkSubAccessTierCheck(b *testing.B) {
	billing := map[string]any{"tier": "pro"}
	user := map[string]any{"tier": "pro"}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = subAccessOf(billing, user)
	}
}

func TestSubAccessTierClassification(t *testing.T) {
	cases := []struct {
		tier string
		want bool
	}{
		{"pro", true},
		{"enterprise", true},
		{"team", true},
		{"free", false},
		{"none", false},
		{"null", false},
		{"", false},
		{"FREE", false}, // the (?i) flag must keep matching case-insensitively
	}
	for _, tc := range cases {
		billing := map[string]any{}
		if tc.tier != "" {
			billing["tier"] = tc.tier
		}
		user := map[string]any{}
		if tc.tier != "" {
			user["tier"] = tc.tier
		}
		if got := subAccessOf(billing, user); got != tc.want {
			t.Errorf("tier %q: subAccessOf=%v want %v", tc.tier, got, tc.want)
		}
	}
}

// TestSubAccessTierCheckAllocationBound is the fails-on-base proof for a perf
// change: per-call compilation allocates heavily, the compiled var does not.
// On base this fails at ~92 allocs/op; on the fix it passes at <=2.
func TestSubAccessTierCheckAllocationBound(t *testing.T) {
	billing := map[string]any{"tier": "pro"}
	user := map[string]any{"tier": "pro"}
	// Warm every lazy path once so the measurement sees the steady state.
	_ = subAccessOf(billing, user)

	avg := testing.AllocsPerRun(100, func() {
		_ = subAccessOf(billing, user)
	})
	if avg > 2 {
		t.Fatalf("subAccessOf allocates %.1f objects per call (bound 2) — the tier regex is being recompiled", avg)
	}
}
