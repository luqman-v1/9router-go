package middleware

// The token bucket: the TPM charge, its settlement against the real usage and
// the retry delay a refused charge reports.

import (
	"time"
)

// SettleTokenUsage reconciles a reservation against what the turn actually cost.
//
// The pre-dispatch charge is an estimate read off the request body; the real
// cost is only known once the response has been metered. Without this the bucket
// drifts in one direction forever: an over-estimate permanently starves a key
// that is well inside its budget, and an under-estimate lets it spend past the
// very limit that exists to bound it.
//
// Only an under-estimate is corrected. Refunding the surplus would let a client
// bank credit by over-stating its prompt, which is precisely what a token limit
// has to resist.
func (rl *RateLimiter) SettleTokenUsage(keyID string, tpm, reserved, actual int) {
	if tpm <= 0 || keyID == "" || actual <= reserved {
		return
	}

	rl.mu.Lock()
	defer rl.mu.Unlock()
	bucket, exists := rl.tokens[keyID]
	if !exists {
		return
	}
	bucket.tokens -= float64(actual - reserved)
	if bucket.tokens < 0 {
		bucket.tokens = 0
	}
}

// RefundTPM gives back a token-bucket charge that was taken for a request the
// queue then refused.
//
// This is NOT SettleTokenUsage: settle only corrects an under-estimate and
// never refunds, precisely so a client cannot bank credit by over-stating a
// prompt. Here the request was never dispatched, so the charge is not a spend at
// all and the full amount comes back. The refund is capped at the bucket's own
// limit so a refund can never create more headroom than the key was ever given.
func (rl *RateLimiter) RefundTPM(keyID string, tpm, amount int) {
	if tpm <= 0 || keyID == "" || amount <= 0 {
		return
	}
	rl.mu.Lock()
	defer rl.mu.Unlock()
	bucket, exists := rl.tokens[keyID]
	if !exists {
		return
	}
	bucket.tokens += float64(amount)
	if bucket.tokens > float64(tpm) {
		bucket.tokens = float64(tpm)
	}
}

// windowRetryAfter reports how long until the axis that refused has room. It is
// computed against that axis's own window: a request refused by the daily
// ceiling must not be told to retry in a minute, which the minute window would
// answer even though it is not what blocked.
func (rl *RateLimiter) windowRetryAfter(keyID string, spans []windowSpan, axis string) int {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	list, exists := rl.windows[keyID]
	if !exists || len(list.stamps) == 0 {
		return 1
	}
	length := rl.window
	for _, span := range spans {
		if span.axis == axis {
			length = span.length
			break
		}
	}
	now := time.Now()
	cutoff := now.Add(-length)
	var oldest time.Time
	for _, t := range list.stamps {
		if t.After(cutoff) && (oldest.IsZero() || t.Before(oldest)) {
			oldest = t
		}
	}
	if oldest.IsZero() {
		return 1
	}
	retryAfter := oldest.Add(length).Sub(now)
	if retryAfter < 0 {
		retryAfter = 0
	}
	return int(retryAfter.Seconds()) + 1
}

func (rl *RateLimiter) checkTPM(keyID string, tpm int, tokens int, now time.Time) bool {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	bucket, exists := rl.tokens[keyID]
	if !exists {
		bucket = &tokenBucket{
			tokens:     float64(tpm),
			lastRefill: now,
		}
		rl.tokens[keyID] = bucket
	}

	// Refill tokens based on elapsed time
	elapsed := now.Sub(bucket.lastRefill).Seconds()
	if elapsed > 0 {
		refillRate := float64(tpm) / rl.window.Seconds()
		bucket.tokens += elapsed * refillRate
		if bucket.tokens > float64(tpm) {
			bucket.tokens = float64(tpm)
		}
		bucket.lastRefill = now
	}

	if bucket.tokens < float64(tokens) {
		return false
	}

	bucket.tokens -= float64(tokens)
	return true
}

func (rl *RateLimiter) tpmRetryAfter(keyID string, tpm int, tokens int) int {
	rl.mu.Lock()
	defer rl.mu.Unlock()

	bucket, exists := rl.tokens[keyID]
	if !exists {
		return 1
	}

	deficit := float64(tokens) - bucket.tokens
	if deficit <= 0 {
		return 1
	}

	refillRate := float64(tpm) / rl.window.Seconds()
	retryAfter := deficit / refillRate
	return int(retryAfter) + 1
}
