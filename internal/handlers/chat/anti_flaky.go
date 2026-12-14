package chat

import (
	"net/http"
	"strconv"
)

// Anti-flaky guard wiring on the chat path (9router-pro v0.5.104-pro.4):
// a finished non-streaming 200 that is empty or degenerate is retried on
// another account of the same model, at most twice, and the last flaky
// response is served rather than failed. The pure verdict lives in
// internal/proxy (IsFlakyResponse); this file holds the retry budget and
// the retry-count header the response carries.

// antiFlakyRetryCap is the retry budget of the anti-flaky guard, per
// request pass. It is a constant rather than a setting: the Pro behaviour
// fixes the default at 2 and this repo has no settings surface for it yet.
const antiFlakyRetryCap = 2

// antiFlakyRetryHeader reports how many anti-flaky retries preceded the
// response the client received, alongside the existing x-9router-* route
// headers. It is set only when at least one retry happened.
const antiFlakyRetryHeader = "x-9router-antiflaky-retries"

// noteAntiFlakyRetry records the anti-flaky retry count on the response
// headers before the retrying attempt is dispatched, so the answer that
// finally reaches the client carries how many flaky responses preceded it.
func noteAntiFlakyRetry(w http.ResponseWriter, retries int) {
	if w == nil || retries <= 0 || !isRouteHeadersEnabled() {
		return
	}
	w.Header().Set(antiFlakyRetryHeader, strconv.Itoa(retries))
}
