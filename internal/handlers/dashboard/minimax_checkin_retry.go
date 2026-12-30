package dashboard

import (
	"context"
	"time"
)

// The international site's minimax-cloud signin endpoints answer HTTP
// 500 intermittently — on 2026-12-11 most international accounts got a
// 500 from the status read while the same request succeeded moments
// later (magpie plugins#2326), and the claim 500'd the same way. A
// single attempt turns that into a failed check-in in the quota
// tracker, so the check-in's two calls retry a 5xx a bounded number of
// times. A 401 is never retried here: it falls through to the one
// sign-in renewal in CheckMiniMaxCode, exactly as before. The claim is
// safe to re-ask after an ambiguous 500: an already-claimed day answers
// claim_result 2.
const miniMaxCheckinMaxAttempts = 10

// miniMaxCheckinRetryBackoff is the wait before retry attempt (0-based:
// the wait after the first failure is backoff(0)). A variable so tests
// can zero it; production waits 500ms doubling to a 3s cap.
var miniMaxCheckinRetryBackoff = func(attempt int) time.Duration {
	d := 500 * time.Millisecond
	for i := 0; i < attempt && d < 3*time.Second; i++ {
		d *= 2
	}
	if d > 3*time.Second {
		return 3 * time.Second
	}
	return d
}

// retryMiniMaxCheckinCall runs one check-in call, re-asking it while it
// answers 5xx, up to miniMaxCheckinMaxAttempts in total. Any other
// error (401/403 refusal, business envelope, malformed panel inputs)
// returns at once.
func retryMiniMaxCheckinCall(ctx context.Context, call func() (map[string]any, error)) (map[string]any, error) {
	var env map[string]any
	var err error
	for attempt := 0; attempt < miniMaxCheckinMaxAttempts; attempt++ {
		env, err = call()
		if err == nil || !miniMaxCodeIs5xx(err) || attempt == miniMaxCheckinMaxAttempts-1 {
			return env, err
		}
		timer := time.NewTimer(miniMaxCheckinRetryBackoff(attempt))
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	return env, err
}
