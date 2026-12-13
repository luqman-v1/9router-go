package middleware

import "time"

// The wait queue and the window arithmetic are the rate limiter's primitives: one
// holds the callers parked for room, the other measures how much of a window a key
// has spent. Neither knows anything about plans, budgets or the limiter that drives
// them, so they sit beside it rather than inside it — and the file holding the
// limiter stays a file about limiting rather than a file about the two data
// structures underneath it.

// waitQueue is the FIFO of parked requests for one key.
type waitQueue struct {
	waiters []*waiter
}

// waiter is one parked request. grant is buffered(1) so a pump can hand over a
// slot without blocking on a caller that has already timed out; the caller
// closes the loop by re-checking whether it still holds the grant.
type waiter struct {
	grant chan struct{}
	// spans and concurrency are the limits this waiter is queued under. They
	// are captured at enqueue so the pump admits the head against exactly the
	// same limits the caller was refused under, rather than re-deriving them
	// from a key whose configuration may have changed.
	spans       []windowSpan
	concurrency int
	// done is set when the waiter gives up (timeout or cancellation), so the
	// pump can discard it without granting.
	done bool
}

// newWaiter builds a parked request. The grant channel is buffered(1) so a pump
// can hand over a slot without blocking on a caller that has already timed out;
// the caller closes the loop by re-checking whether it still holds the grant.
func newWaiter(spans []windowSpan, concurrency int) *waiter {
	return &waiter{grant: make(chan struct{}, 1), spans: spans, concurrency: concurrency}
}

type slidingWindow struct {
	stamps []time.Time
}

// windowSpan is one request-counter window and its ceiling.
//
// The limiter used to hold a single window, so RPM was the only request rate
// it could express. A reseller tier is a set of nested windows: a minute cap
// to keep a burst civil, an hour cap for the tier's shape, and a day cap for
// what the account may spend. They share the stamp list, because one admitted
// request is one count in every window, so adding a window costs a comparison,
// not another list.
type windowSpan struct {
	limit  int
	length time.Duration
	axis   string
}

// hourWindow and dayWindow are package constants rather than fields so a test
// can express a small ceiling without waiting an hour; the span list itself is
// built per call from the key's limits.
const (
	hourWindow = time.Hour
	dayWindow  = 24 * time.Hour
)

// spansFor builds the active windows for one key's limits. A zero ceiling means
// the operator did not configure that window, so it is omitted rather than
// treated as an unlimited window every stamp has to be compared against.
func spansFor(rpm, rph, rpd int, minute time.Duration) []windowSpan {
	spans := make([]windowSpan, 0, 3)
	if rpm > 0 {
		spans = append(spans, windowSpan{limit: rpm, length: minute, axis: "rpm"})
	}
	if rph > 0 {
		spans = append(spans, windowSpan{limit: rph, length: hourWindow, axis: "rph"})
	}
	if rpd > 0 {
		spans = append(spans, windowSpan{limit: rpd, length: dayWindow, axis: "rpd"})
	}
	return spans
}

// longestSpan returns the widest active window. A key with no window caps has
// no span, and the caller stores nothing.
func longestSpan(spans []windowSpan) time.Duration {
	var out time.Duration
	for _, s := range spans {
		if s.length > out {
			out = s.length
		}
	}
	return out
}
