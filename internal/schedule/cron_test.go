package schedule

import (
	"testing"
	"time"
)

// MatchesCron ports OmniRoute src/lib/jobs/cronMatch.ts: a dependency-free
// 5-field matcher evaluated against local server time. The day-of-week field
// follows the issue #2708 contract (Vixie): 0-7 with 0 and 7 both meaning
// Sunday, a deliberate widening of OmniRoute's 0-6 field range.

func mustTime(t *testing.T, expr string) time.Time {
	t.Helper()
	ts, err := time.ParseInLocation(time.DateTime, expr, time.Local)
	if err != nil {
		t.Fatalf("parse fixture time %q: %v", expr, err)
	}
	return ts
}

func TestMatchesCron(t *testing.T) {
	tests := []struct {
		name string
		expr string
		at   string // YYYY-MM-DD HH:MM:SS local
		want bool
	}{
		{"wildcard matches everything", "* * * * *", "2026-03-15 09:07:00", true},
		{"minute match", "7 * * * *", "2026-03-15 09:07:00", true},
		{"minute mismatch", "7 * * * *", "2026-03-15 09:08:00", false},
		{"hour match", "0 9 * * *", "2026-03-15 09:00:00", true},
		{"hour mismatch", "0 9 * * *", "2026-03-15 10:00:00", false},
		{"month match", "0 0 1 3 *", "2026-03-01 00:00:00", true},
		{"month mismatch", "0 0 1 3 *", "2026-04-01 00:00:00", false},
		{"range", "0 9-17 * * *", "2026-03-15 12:00:00", true},
		{"range exclusive end", "0 9-17 * * *", "2026-03-15 18:00:00", false},
		{"list", "0 0 1,15 * *", "2026-03-15 00:00:00", true},
		{"list miss", "0 0 1,15 * *", "2026-03-14 00:00:00", false},
		{"step", "*/15 * * * *", "2026-03-15 09:45:00", true},
		{"step miss", "*/15 * * * *", "2026-03-15 09:50:00", false},
		{"range with step", "0 9-17/2 * * *", "2026-03-15 15:00:00", true},
		{"range with step miss", "0 9-17/2 * * *", "2026-03-15 16:00:00", false},
		{"single value with step", "5/10 * * * *", "2026-03-15 09:25:00", true},
		{"day-of-month match", "0 0 15 * *", "2026-03-15 00:00:00", true},
		// Vixie day-of-week: 0 and 7 are both Sunday.
		{"dow 0 is sunday", "0 0 * * 0", "2026-03-15 00:00:00", true}, // 2026-03-15 is a Sunday
		{"dow 7 is sunday", "0 0 * * 7", "2026-03-15 00:00:00", true},
		{"dow 0 not saturday", "0 0 * * 0", "2026-03-14 00:00:00", false},
		{"dow 7 not saturday", "0 0 * * 7", "2026-03-14 00:00:00", false},
		{"dow monday", "0 0 * * 1", "2026-03-16 00:00:00", true},
		// Standard cron day combining: when BOTH day-of-month and day-of-week
		// are restricted, either one may fire (OR). When only one is restricted,
		// that one alone must match.
		{"dom and dow restricted: dom matches", "0 0 15 * 1", "2026-03-15 00:00:00", true},
		{"dom and dow restricted: dow matches", "0 0 15 * 1", "2026-03-16 00:00:00", true},
		{"dom and dow restricted: neither", "0 0 15 * 1", "2026-03-17 00:00:00", false},
		{"dom only restricted", "0 0 15 * *", "2026-03-16 00:00:00", false},
		{"dow only restricted", "0 0 * * 1", "2026-03-17 00:00:00", false},
		{"dom wildcard dow range", "0 0 * * 1-5", "2026-03-16 00:00:00", true}, // Monday
		{"dom wildcard dow range weekend", "0 0 * * 1-5", "2026-03-15 00:00:00", false},
		// Invalid expressions never fire and never panic.
		{"too few fields", "* * * *", "2026-03-15 09:07:00", false},
		{"too many fields", "* * * * * *", "2026-03-15 09:07:00", false},
		{"minute out of range", "60 * * * *", "2026-03-15 09:07:00", false},
		{"hour out of range", "* 24 * * *", "2026-03-15 09:07:00", false},
		{"dom out of range", "0 0 32 * *", "2026-03-15 09:07:00", false},
		{"month out of range", "0 0 * 13 *", "2026-03-15 09:07:00", false},
		{"dow out of range", "0 0 * * 8", "2026-03-15 09:07:00", false},
		{"reversed range", "0 17-9 * * *", "2026-03-15 09:07:00", false},
		{"zero step", "*/0 * * * *", "2026-03-15 09:07:00", false},
		{"garbage field", "banana * * * *", "2026-03-15 09:07:00", false},
		{"empty expression", "", "2026-03-15 09:07:00", false},
		{"extra whitespace is tolerated", "7   *  * * *", "2026-03-15 09:07:00", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			at := mustTime(t, tt.at)
			got := MatchesCron(tt.expr, at)
			if got != tt.want {
				t.Errorf("MatchesCron(%q, %s) = %v, want %v", tt.expr, tt.at, got, tt.want)
			}
		})
	}
}
