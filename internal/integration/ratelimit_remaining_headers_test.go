//go:build integration

package integration

import (
	"net/http"
	"strconv"
	"testing"
)

// TestAdmittedRequestsCarryRemainingQuota is the end-to-end pin: a key
// with an RPM ceiling receives the remaining-quota headers on a 200,
// with numbers that count the request just admitted — a client can pace
// itself against its ceiling instead of colliding with it to learn its
// budget.
func TestAdmittedRequestsCarryRemainingQuota(t *testing.T) {
	env, _ := newProviderEnv(t)
	id, plaintext := limitKey(t, env, "remaining")
	if put := env.Put(t, "/api/keys/"+id, map[string]any{"rateLimitRpm": 3}); put.Status != http.StatusOK {
		t.Fatalf("set rate limit: status %d: %s", put.Status, truncate(put.Body))
	}

	res := env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false), WithAPIKey(plaintext))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}

	if got := res.Header.Get("X-RateLimit-Limit-RPM"); got != "3" {
		t.Errorf("X-RateLimit-Limit-RPM = %q, want the configured 3", got)
	}
	// The admitted request is counted: one of three spent, two left.
	if got := res.Header.Get("X-RateLimit-Remaining-RPM"); got != "2" {
		t.Errorf("X-RateLimit-Remaining-RPM = %q, want 2 — the number must count the request just admitted", got)
	}
	// The RFC-draft standard names carry RPM, the same spelling the 429
	// path already emits, so one client parser serves both responses.
	if got := res.Header.Get("X-RateLimit-Limit"); got != "3" {
		t.Errorf("X-RateLimit-Limit = %q, want 3", got)
	}
	if got := res.Header.Get("X-RateLimit-Remaining"); got != "2" {
		t.Errorf("X-RateLimit-Remaining = %q, want 2", got)
	}
	reset := res.Header.Get("X-RateLimit-Reset")
	if reset == "" {
		t.Fatal("X-RateLimit-Reset missing, want the epoch the window frees a slot")
	}
	if epoch, err := strconv.ParseInt(reset, 10, 64); err != nil || epoch <= 0 {
		t.Errorf("X-RateLimit-Reset = %q, want a positive epoch second", reset)
	}

	// Second request: the headroom decreases by exactly one — the header
	// tracks the live window, not a static decorator.
	second := env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false), WithAPIKey(plaintext))
	if second.Status != http.StatusOK {
		t.Fatalf("second request = %d, want 200 (body: %s)", second.Status, truncate(second.Body))
	}
	if got := second.Header.Get("X-RateLimit-Remaining-RPM"); got != "1" {
		t.Errorf("second X-RateLimit-Remaining-RPM = %q, want 1", got)
	}

	// The refusal path keeps its own vocabulary untouched: remaining 0
	// and the axis names still name which ceiling was hit.
	third := env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false), WithAPIKey(plaintext))
	if third.Status != http.StatusOK {
		t.Fatalf("third request = %d, want 200 (body: %s)", third.Status, truncate(third.Body))
	}
	refused := env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false), WithAPIKey(plaintext))
	if refused.Status != http.StatusTooManyRequests {
		t.Fatalf("fourth request = %d, want 429", refused.Status)
	}
	if got := refused.Header.Get("X-RateLimit-Remaining"); got != "0" {
		t.Errorf("429 X-RateLimit-Remaining = %q, want 0 — the rejection header must not change", got)
	}
}

// TestAdmittedRequestsWithoutLimitsCarryNoQuotaHeaders is the
// performance half: a key with no configured ceiling — the common case
// on a fresh install — receives none of the new headers, so an operator
// who does not use the limiter pays nothing for the feature.
func TestAdmittedRequestsWithoutLimitsCarryNoQuotaHeaders(t *testing.T) {
	env, _ := newProviderEnv(t)

	res := env.Post(t, "/v1/chat/completions", ChatBody("deepseek/deepseek-chat", false))
	if res.Status != http.StatusOK {
		t.Fatalf("POST /v1/chat/completions = %d, want 200 (body: %s)", res.Status, truncate(res.Body))
	}
	for _, header := range []string{
		"X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Reset",
		"X-RateLimit-Limit-RPM", "X-RateLimit-Remaining-RPM",
	} {
		if got := res.Header.Get(header); got != "" {
			t.Errorf("%s = %q, want absent when the key has no armed axis", header, got)
		}
	}
}
