package budget

import (
	"testing"
	"time"
)

// The temporary top-up (#2723): the raise applies only while the RFC3339
// expiry is in the future, and everything unset/unparseable/expired leaves
// the base cap untouched — the base budget is never edited, reversion is a
// read-time comparison, and there is no reset job to test.
func TestApplyTempRaise(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	future := now.Add(time.Hour).Format(time.RFC3339)
	past := now.Add(-time.Hour).Format(time.RFC3339)
	// A zone-offset spelling of the same future instant must behave like Z.
	futurePlus := now.Add(time.Hour).In(time.FixedZone("CST", 8*3600)).Format(time.RFC3339)

	cases := []struct {
		name   string
		base   int64
		raise  int64
		expiry string
		want   int64
	}{
		{"inside the window the cap is base + raise", 1_000_000, 4_000_000, future, 5_000_000},
		{"a zone-offset expiry is the same instant", 1_000_000, 4_000_000, futurePlus, 5_000_000},
		{"at the expiry instant the raise has ended", 1_000_000, 4_000_000, now.Format(time.RFC3339), 1_000_000},
		{"after the expiry the base reverts", 1_000_000, 4_000_000, past, 1_000_000},
		{"no expiry raises nothing", 1_000_000, 4_000_000, "", 1_000_000},
		{"no raise leaves the base alone", 1_000_000, 0, future, 1_000_000},
		{"a negative raise leaves the base alone", 1_000_000, -5, future, 1_000_000},
		{"a bare duration is not a point in time and raises nothing", 1_000_000, 4_000_000, "30d", 1_000_000},
		{"no base budget arms the raise alone", 0, 2_000_000, future, 2_000_000},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ApplyTempRaise(tc.base, tc.raise, tc.expiry, now); got != tc.want {
				t.Errorf("ApplyTempRaise(%d, %d, %q) = %d, want %d", tc.base, tc.raise, tc.expiry, got, tc.want)
			}
		})
	}
}
