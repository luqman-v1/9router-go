package middleware

import "time"

type waitQueue struct {
	waiters []*waiter
}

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

func newWaiter(spans []windowSpan, concurrency int) *waiter {
	return &waiter{grant: make(chan struct{}, 1), spans: spans, concurrency: concurrency}
}

type slidingWindow struct {
	stamps []time.Time
}

type windowSpan struct {
	limit  int
	length time.Duration
	axis   string
}

const (
	hourWindow = time.Hour
	dayWindow  = 24 * time.Hour
)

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

func longestSpan(spans []windowSpan) time.Duration {
	var out time.Duration
	for _, s := range spans {
		if s.length > out {
			out = s.length
		}
	}
	return out
}
