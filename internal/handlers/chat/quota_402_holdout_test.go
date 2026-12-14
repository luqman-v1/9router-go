package chat

import (
	"net/http"
	"testing"
	"time"

	"9router/proxy/internal/providers"
)

// The billing hold-out (issue #2330, operator behaviour proven in
// 9router-pro v0.5.109-pro.33 — "Billing-exhausted 402 hold-out (XRouter
// #57)"): an HTTP 402 from a topped-out provider holds the ACCOUNT out of
// rotation on the long billing window, never the generic quota cooldown, and
// the response's reset hint measures the hold when the response carries one.
// A healthy usage read releases the hold early
// (TestGetConnectionUsageReleases402Holdout in internal/handlers/dashboard).

func Test402HoldoutUsesBillingWindowNotQuotaCooldown(t *testing.T) {
	// base is the generic quota cooldown a 402 earns from the classifier
	// today; the hold-out must not inherit it.
	base := time.Duration(providers.QuotaExhaustedCooldownMs) * time.Millisecond
	ue := &upstreamError{
		StatusCode: http.StatusPaymentRequired,
		Header:     http.Header{},
		Body:       []byte(`{"error":{"message":"Your credit balance is too low to access the API"}}`),
	}
	got := time.Duration(retryableCooldownSec(http.StatusPaymentRequired, base, ue, "deepseek")) * time.Second
	if got != 24*time.Hour {
		t.Fatalf("402 hold-out = %v, want the 24h billing window (generic quota cooldown = %v)", got, base)
	}
}

func Test402HoldoutHonorsResetHint(t *testing.T) {
	base := time.Duration(providers.QuotaExhaustedCooldownMs) * time.Millisecond
	// A Retry-After longer than the fallback window extends the hold-out.
	ue := &upstreamError{
		StatusCode: http.StatusPaymentRequired,
		Header:     http.Header{"Retry-After": []string{"172800"}},
	}
	if got := time.Duration(retryableCooldownSec(http.StatusPaymentRequired, base, ue, "deepseek")) * time.Second; got != 48*time.Hour {
		t.Fatalf("402 hold-out with Retry-After = %v, want 48h", got)
	}
	// A documented body reset field measures it too.
	resetAt := time.Now().UTC().Add(30 * 24 * time.Hour)
	ue2 := &upstreamError{
		StatusCode: http.StatusPaymentRequired,
		Body:       []byte(`{"error":{"resets_at":"` + resetAt.Format(time.RFC3339) + `"}}`),
	}
	got := time.Duration(retryableCooldownSec(http.StatusPaymentRequired, base, ue2, "deepseek")) * time.Second
	if got < 29*24*time.Hour || got > 31*24*time.Hour {
		t.Fatalf("402 hold-out with resets_at = %v, want ~30d", got)
	}
}

func Test402HoldoutCapsHostileHint(t *testing.T) {
	base := time.Duration(providers.QuotaExhaustedCooldownMs) * time.Millisecond
	ue := &upstreamError{
		StatusCode: http.StatusPaymentRequired,
		Header:     http.Header{"Retry-After": []string{"99999999"}},
	}
	if got := time.Duration(retryableCooldownSec(http.StatusPaymentRequired, base, ue, "deepseek")) * time.Second; got != 31*24*time.Hour {
		t.Fatalf("402 hold-out with hostile hint = %v, want the 31d cap", got)
	}
}

func Test402HoldoutLeavesOther4xxUnchanged(t *testing.T) {
	ue := &upstreamError{
		StatusCode: http.StatusBadRequest,
		Header:     http.Header{},
		Body:       []byte(`{"error":{"message":"bad request"}}`),
	}
	if got := retryableCooldownSec(http.StatusBadRequest, 30*time.Second, ue, "deepseek"); got != 30 {
		t.Fatalf("400 cooldown = %d, want the base 30 unchanged", got)
	}
	// A 429 still reads its Retry-After (existing behaviour).
	ue429 := &upstreamError{
		StatusCode: http.StatusTooManyRequests,
		Header:     http.Header{"Retry-After": []string{"90"}},
	}
	if got := retryableCooldownSec(http.StatusTooManyRequests, 2*time.Second, ue429, "deepseek"); got != 90 {
		t.Fatalf("429 cooldown = %d, want the Retry-After 90", got)
	}
}
