package middleware

import (
	"net/http/httptest"
	"testing"
	"time"
)

// TestRemainingQuotaCountsTheInFlightRequest pins the success-path
// numbers: the stamp and the token charge the admit path already
// recorded are counted, so a key on RPM 5 that just sent its second
// request sees 3 left — not 4, which would bill it for a request it
// already spent.
func TestRemainingQuotaCountsTheInFlightRequest(t *testing.T) {
	rl := NewRateLimiter(time.Minute)
	key := "k-remaining"
	limits := Limits{RPM: 5}

	for range 2 {
		ok, _, _ := rl.Check(key, limits.RPM, 0, 0, 0)
		if !ok {
			t.Fatal("admit refused a key well under its ceiling")
		}
	}

	quota := rl.RemainingQuota(key, limits)
	if len(quota.axes) != 1 {
		t.Fatalf("axes = %+v, want the single armed RPM axis", quota.axes)
	}
	if got := quota.axes[0]; got.Name != "RPM" || got.Limit != 5 || got.Remaining != 3 {
		t.Fatalf("RPM axis = %+v, want {RPM 5 3}", got)
	}
	if quota.reset <= time.Now().Unix() {
		t.Errorf("reset = %d, want a future epoch — the window has not freed a slot yet", quota.reset)
	}

	rec := httptest.NewRecorder()
	writeRemainingRateLimitHeaders(rec, quota)
	if got := rec.Header().Get("X-RateLimit-Limit-RPM"); got != "5" {
		t.Errorf("X-RateLimit-Limit-RPM = %q, want 5", got)
	}
	if got := rec.Header().Get("X-RateLimit-Remaining-RPM"); got != "3" {
		t.Errorf("X-RateLimit-Remaining-RPM = %q, want 3", got)
	}
	// The RFC-draft standard names mirror RPM, exactly as the rejection
	// path spells them, so one client parser serves both responses.
	if got := rec.Header().Get("X-RateLimit-Limit"); got != "5" {
		t.Errorf("X-RateLimit-Limit = %q, want 5", got)
	}
	if got := rec.Header().Get("X-RateLimit-Remaining"); got != "3" {
		t.Errorf("X-RateLimit-Remaining = %q, want 3", got)
	}
	if got := rec.Header().Get("X-RateLimit-Reset"); got == "" {
		t.Error("X-RateLimit-Reset missing, want the epoch the window frees")
	}
	// An axis that is not armed must not appear at all: a key with no
	// TPM cap has no token headroom to report.
	if got := rec.Header().Get("X-RateLimit-Limit-TPM"); got != "" {
		t.Errorf("X-RateLimit-Limit-TPM = %q, want absent for an unarmed axis", got)
	}
}

// TestRemainingQuotaTokenAxisReflectsTheCharge pins the TPM axis: the
// charge the middleware takes before the queue is already deducted, so
// the header shows the post-charge bucket, and the number lands inside
// [0, ceiling].
func TestRemainingQuotaTokenAxisReflectsTheCharge(t *testing.T) {
	rl := NewRateLimiter(time.Minute)
	key := "k-tpm"
	limits := Limits{TPM: 1000}

	ok, _, _ := rl.Check(key, 0, limits.TPM, 0, 400)
	if !ok {
		t.Fatal("admit refused a key with a full bucket")
	}

	quota := rl.RemainingQuota(key, limits)
	if len(quota.axes) != 1 || quota.axes[0].Name != "TPM" {
		t.Fatalf("axes = %+v, want the single TPM axis", quota.axes)
	}
	// 600 left exactly; allow the refill that the lazy read itself
	// performs to have added a fraction, never a whole token's worth of
	// drift in a test that runs in microseconds.
	if got := quota.axes[0].Remaining; got < 600 || got > 1000 {
		t.Fatalf("TPM remaining = %d, want 600..1000 (600 exact, plus refill)", got)
	}
	if got := quota.axes[0].Limit; got != 1000 {
		t.Errorf("TPM limit = %d, want 1000", got)
	}
}

// TestRemainingQuotaConcurrencyAxisCountsInFlight pins the concurrency
// axis against the same counter ReleaseConcurrency decrements.
func TestRemainingQuotaConcurrencyAxisCountsInFlight(t *testing.T) {
	rl := NewRateLimiter(time.Minute)
	key := "k-conc"
	limits := Limits{Concurrency: 2}

	if _, ok := rl.Acquire(t.Context(), key, 0, limits.Concurrency, time.Second); !ok {
		t.Fatal("acquire refused an empty key")
	}

	quota := rl.RemainingQuota(key, limits)
	if len(quota.axes) != 1 || quota.axes[0].Name != "Concurrency" {
		t.Fatalf("axes = %+v, want the single Concurrency axis", quota.axes)
	}
	if got := quota.axes[0].Remaining; got != 1 {
		t.Errorf("concurrency remaining = %d, want 1 of 2 slots held", got)
	}

	rl.ReleaseConcurrency(key)
	quota = rl.RemainingQuota(key, limits)
	if got := quota.axes[0].Remaining; got != 2 {
		t.Errorf("concurrency remaining after release = %d, want 2", got)
	}
}

// TestRemainingQuotaIsInertWithoutArmedAxes is the performance pin: a
// key with no limits — the common case on a fresh install — returns an
// empty quota, and the writer then emits no header at all.
func TestRemainingQuotaIsInertWithoutArmedAxes(t *testing.T) {
	rl := NewRateLimiter(time.Minute)
	// One admitted request, so the key has live window state to read:
	// the emptiness must come from the unarmed limits, not from an
	// absent entry masking the read.
	if ok, _, _ := rl.Check("k-none", 0, 0, 0, 0); !ok {
		t.Fatal("admit refused a key with no limits configured")
	}

	quota := rl.RemainingQuota("k-none", Limits{})
	if len(quota.axes) != 0 || quota.reset != 0 {
		t.Fatalf("quota = %+v, want empty for unarmed limits", quota)
	}

	rec := httptest.NewRecorder()
	writeRemainingRateLimitHeaders(rec, quota)
	for _, header := range []string{
		"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset",
		"X-RateLimit-Limit-RPM", "X-RateLimit-Remaining-RPM",
	} {
		if got := rec.Header().Get(header); got != "" {
			t.Errorf("%s = %q, want absent when no axis is armed", header, got)
		}
	}
}

// TestRemainingQuotaNeverReportsNegative pins the floor: a key whose
// window count already sits at its ceiling (the state the concurrency
// queue can produce) reports zero headroom, never an underflow a client
// would read as a bug or a negative remaining budget.
func TestRemainingQuotaNeverReportsNegative(t *testing.T) {
	rl := NewRateLimiter(time.Minute)
	key := "k-at-ceiling"
	limits := Limits{RPM: 1}

	// Two stamps against a ceiling of one: the over-ceiling state, put
	// in place directly rather than through an admission that would
	// refuse the second.
	now := time.Now()
	rl.mu.Lock()
	rl.windows[key] = &slidingWindow{stamps: []time.Time{now, now}}
	rl.mu.Unlock()

	quota := rl.RemainingQuota(key, limits)
	for _, axis := range quota.axes {
		if axis.Remaining < 0 {
			t.Fatalf("axis %s reported negative remaining %d", axis.Name, axis.Remaining)
		}
	}
	if len(quota.axes) != 1 || quota.axes[0].Remaining != 0 {
		t.Fatalf("axes = %+v, want one RPM axis floored at 0", quota.axes)
	}
}
