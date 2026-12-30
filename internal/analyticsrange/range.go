package analyticsrange

import (
	"strconv"
	"strings"
	"time"
)

const maxWindowHours = 10 * 365 * 24

// Window is a resolved time window. The zero value is the unbounded window, so
// a caller that never resolves one reads the whole ledger — which is what these
// analytics did before any window was plumbed through.
type Window struct {
	// cutoff is the inclusive lower bound of the window. The zero time means
	// unbounded.
	cutoff time.Time
	// hours is the window's width in hours, rounded up. Zero for unbounded.
	hours int
}

func (w Window) Cutoff() time.Time { return w.cutoff }

func (w Window) Hours() int { return w.hours }

func (w Window) Unbounded() bool { return w.cutoff.IsZero() }

func (w Window) Label(requested string) string {
	if w.Unbounded() {
		return "all"
	}
	return requested
}

// Resolve maps a period parameter onto a window.
//
// Accepted: today, 24h, 7d, 30d, 60d, all, and the <n>d / <n>h forms. `today`
// is anchored at local midnight rather than measured back 24 hours, so "Today"
// and "Last 24 hours" stay distinguishable in the label the operator picked.
//
// now is a parameter rather than read from the clock so a caller resolving
// several ranges for one response gets one instant.
func Resolve(raw string, now time.Time) Window {
	raw = strings.ToLower(strings.TrimSpace(raw))

	switch raw {
	case "", "24h":
		return since(now, 24*time.Hour)
	case "today":
		midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
		return bounded(now, midnight)
	case "month":
		// Month-to-date, not "the last 30 days": the window opens at local
		// midnight on the 1st, so a calendar month and a rolling 30-day window
		// stay distinguishable in the label the operator picked. Truncating to
		// the day is not enough on the 1st — a request at 00:30 would otherwise
		// reach back into the previous month — hence the explicit date.
		monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
		return bounded(now, monthStart)
	case "7d":
		return since(now, 7*24*time.Hour)
	case "30d":
		return since(now, 30*24*time.Hour)
	case "60d":
		return since(now, 60*24*time.Hour)
	case "all":
		return Window{}
	}

	if n, ok := count(raw, 'd'); ok {
		return since(now, time.Duration(n)*24*time.Hour)
	}
	if n, ok := count(raw, 'h'); ok {
		return since(now, time.Duration(n)*time.Hour)
	}

	// Unrecognised input falls back to the 24h default rather than erroring:
	// the SPA can be newer than the gateway it talks to.
	return since(now, 24*time.Hour)
}

func since(now time.Time, width time.Duration) Window {
	return bounded(now, now.Add(-width))
}

func bounded(now, cutoff time.Time) Window {
	cutoff = cutoff.UTC().Truncate(time.Second)
	hours := int(now.Sub(cutoff)/time.Hour) + 1
	if hours > maxWindowHours {
		hours = maxWindowHours
	}
	return Window{cutoff: cutoff, hours: hours}
}

func count(raw string, unit byte) (int, bool) {
	if len(raw) < 2 || raw[len(raw)-1] != unit {
		return 0, false
	}
	digits := raw[:len(raw)-1]
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 {
		return 0, false
	}
	if n > maxWindowHours {
		n = maxWindowHours
	}
	return n, true
}
