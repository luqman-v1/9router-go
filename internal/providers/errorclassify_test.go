package providers

import (
	"net/http"
	"testing"
)

func TestClassifyError_CapacityExhausted(t *testing.T) {
	// Status 503 with MODEL_CAPACITY_EXHAUSTED
	cls := ClassifyError(http.StatusServiceUnavailable, "No capacity available for model gemini-3.8-flash-tiered on the server MODEL_CAPACITY_EXHAUSTED", 0)
	if !cls.ShouldFallback {
		t.Error("expected fallback for capacity exhausted error")
	}
	if cls.NewBackoffLevel != 1 {
		t.Errorf("expected backoff level 1, got %d", cls.NewBackoffLevel)
	}
	if cls.CooldownMs != 2000 {
		t.Errorf("expected 2000ms cooldown, got %d", cls.CooldownMs)
	}
}

func TestClassifyError_ResourceExhausted429(t *testing.T) {
	cls := ClassifyError(http.StatusTooManyRequests, "Resource has been exhausted (e.g. check quota). RESOURCE_EXHAUSTED", 0)
	if !cls.ShouldFallback {
		t.Error("expected fallback for 429 resource exhausted")
	}
	if cls.NewBackoffLevel != 1 {
		t.Errorf("expected backoff level 1, got %d", cls.NewBackoffLevel)
	}
}

func TestClassifyError_CreditExhaustionParksForAnHour(t *testing.T) {
	// A spent budget is not a rate limit: the exponential ladder must not
	// advance, and the account must be parked for the long quota cooldown
	// instead of the 2-second backoff floor. Retrying a zero balance every
	// two seconds burns a guaranteed-failed upstream call and makes the
	// dashboard show a false recovery.
	//
	// The upstream carries the verdict in its structured code as well as in
	// the prose, and that is what a 400 is judged on: see
	// TestClassifyError_400CreditsNeedStructuredCode.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"insufficient credits", `{"error":{"code":"insufficient_quota","message":"Insufficient credits to complete this request"}}`},
		{"credit balance too low", `{"error":{"code":"credit_balance_too_low","message":"Your credit balance is too low to access the API"}}`},
	} {
		cls := ClassifyError(http.StatusBadRequest, tc.body, 0, []byte(tc.body))
		if !cls.ShouldFallback {
			t.Errorf("expected fallback for %s, got %+v", tc.name, cls)
		}
		if cls.NewBackoffLevel != 0 {
			t.Errorf("expected backoff level unchanged for %s, got %d", tc.name, cls.NewBackoffLevel)
		}
		if cls.CooldownMs != QuotaExhaustedCooldownMs {
			t.Errorf("expected %dms cooldown for %s, got %d", QuotaExhaustedCooldownMs, tc.name, cls.CooldownMs)
		}
	}
	// A 400 that carries no account fault still says nothing about the credential.
	cls := ClassifyError(http.StatusBadRequest, "invalid request body", 0)
	if cls.ShouldFallback {
		t.Errorf("expected no fallback for a plain 400, got %+v", cls)
	}
}

func TestClassifyError_Status503Fallback(t *testing.T) {
	// Plain 503 without specific matching text should trigger backoff via status rule
	cls := ClassifyError(http.StatusServiceUnavailable, "", 0)
	if !cls.ShouldFallback {
		t.Error("expected fallback for 503")
	}
	if cls.NewBackoffLevel != 1 {
		t.Errorf("expected backoff level 1 for 503, got %d", cls.NewBackoffLevel)
	}
}

func TestClassifyError_RequestScoped4xxNoFallback(t *testing.T) {
	// Upstream parity (checkFallbackError): request-scoped 4xx must not lock the account.
	for _, status := range []int{http.StatusBadRequest, http.StatusMethodNotAllowed, http.StatusConflict, http.StatusUnprocessableEntity} {
		cls := ClassifyError(status, "bad request body", 0)
		if cls.ShouldFallback {
			t.Errorf("expected no fallback for %d, got %+v", status, cls)
		}
	}
	// Account-scoped statuses keep fallback.
	for _, status := range []int{http.StatusUnauthorized, http.StatusPaymentRequired, http.StatusForbidden, http.StatusTooManyRequests} {
		cls := ClassifyError(status, "", 0)
		if !cls.ShouldFallback {
			t.Errorf("expected fallback for %d, got %+v", status, cls)
		}
	}
	// 404 keeps its rule (upstream NON_RETRIABLE + status rule).
	cls := ClassifyError(http.StatusNotFound, "", 0)
	if !cls.ShouldFallback {
		t.Errorf("expected fallback for 404, got %+v", cls)
	}
}

func TestClassifyDeepSeekWebAccountRefusals(t *testing.T) {
	// A ban names the account, so it parks it far longer than the generic
	// 2-minute 403 rule would.
	ban := ClassifyErrorForProvider(http.StatusForbidden, "deepseek-web: the upstream refused this account: user is banned", 0, "deepseek-web")
	if !ban.ShouldFallback {
		t.Error("a banned account must fall back")
	}
	if ban.CooldownMs != cooldownBannedAccount {
		t.Errorf("ban cooldown = %dms, want %dms", ban.CooldownMs, cooldownBannedAccount)
	}
	// An address refusal is a different verdict: the account is fine, the
	// egress is not, so the pause is short.
	address := ClassifyErrorForProvider(http.StatusForbidden, "deepseek-web: the upstream refused this address: ip access restricted", 0, "deepseek-web")
	if !address.ShouldFallback {
		t.Error("an address refusal must fall back")
	}
	if address.CooldownMs != cooldownAddressRefused {
		t.Errorf("address cooldown = %dms, want %dms", address.CooldownMs, cooldownAddressRefused)
	}
	// The rules are scoped to deepseek-web: another provider's 403 keeps the
	// generic 2-minute rule.
	other := ClassifyErrorForProvider(http.StatusForbidden, "the upstream refused this account", 0, "gemini")
	if other.CooldownMs != cooldownLong {
		t.Errorf("other provider 403 cooldown = %dms, want %dms", other.CooldownMs, cooldownLong)
	}
}

func TestClassifyError_ImproperlyFormedRequestNoPark(t *testing.T) {
	// "improperly formed request" is a caller payload error, not an account
	// outage: it must not park a healthy account behind cooldownLong. With the
	// rule removed, a 400 that matches no rule falls through to no-fallback.
	cls := ClassifyError(http.StatusBadRequest, "improperly formed request", 0)
	if cls.ShouldFallback {
		t.Errorf("expected no fallback for improperly formed request, got %+v", cls)
	}
	if cls.CooldownMs != 0 {
		t.Errorf("expected zero cooldown for improperly formed request, got %d", cls.CooldownMs)
	}
}

func TestClassifyError_AntigravityTOSBan(t *testing.T) {
	ban := ClassifyErrorForProvider(http.StatusForbidden, "This service has been disabled in this account for violation of Terms of Service.", 0, "antigravity")
	if !ban.ShouldFallback {
		t.Error("expected fallback for Antigravity ToS ban")
	}
	if ban.CooldownMs != cooldownBannedAccount {
		t.Errorf("ban cooldown = %dms, want %dms (24h)", ban.CooldownMs, cooldownBannedAccount)
	}
	// Bare tos_violation is not scoped to cloudcode-pa, so it does not earn
	// the 24h ban cooldown; it falls through to the generic 403 rule.
	bare := ClassifyErrorForProvider(http.StatusForbidden, "tos_violation", 0, "antigravity")
	if bare.CooldownMs == cooldownBannedAccount {
		t.Errorf("bare tos_violation cooldown = %dms, want %dms (generic 403)", bare.CooldownMs, cooldownLong)
	}
	// Other providers keep the generic 2-minute 403 rule.
	other := ClassifyErrorForProvider(http.StatusForbidden, "tos_violation", 0, "gemini")
	if other.CooldownMs != cooldownLong {
		t.Errorf("other provider 403 cooldown = %dms, want %dms", other.CooldownMs, cooldownLong)
	}

	if !LooksLikePermanentFailure("this service has been disabled in this account") {
		t.Error("expected ban message to classify as permanent failure")
	}
	if !LooksLikePermanentFailure("tos_violation") {
		t.Error("expected tos_violation to classify as permanent failure")
	}
	if LooksLikePermanentFailure("rate limit") {
		t.Error("expected throttle to not classify as permanent failure")
	}
}

// The `rate_limit_exceeded` code is free-pi's hourly cap wording, not a
// verdict every provider shares. With the rule unscoped, Kiro's CreateResponse
// 429 ("Too many requests... rate_limit_exceeded") matched it first and got a
// flat 5s with no backoff level, so the account was re-dialled forever.
// Upstream decolua has no such text rule: every other provider must keep
// its growing exponential backoff.
func TestClassifyError_RateLimitExceededOnlyScopesFreePi(t *testing.T) {
	const text = "Too many requests, please wait before trying again. rate_limit_exceeded"

	tests := []struct {
		name        string
		provider    string
		wantCool    int
		wantBackoff bool
	}{
		{name: "free-pi keeps the hourly short lock", provider: "free-pi", wantCool: cooldownShort},
		{name: "kiro keeps exponential backoff", provider: "kiro", wantCool: GetQuotaCooldown(1), wantBackoff: true},
		{name: "unspecified provider keeps exponential backoff", provider: "", wantCool: GetQuotaCooldown(1), wantBackoff: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClassifyErrorForProvider(http.StatusTooManyRequests, text, 0, tt.provider)
			if got.CooldownMs != tt.wantCool {
				t.Errorf("CooldownMs = %d, want %d", got.CooldownMs, tt.wantCool)
			}
			if gotBackoff := got.NewBackoffLevel > 0; gotBackoff != tt.wantBackoff {
				t.Errorf("backoff = %v, want %v", gotBackoff, tt.wantBackoff)
			}
		})
	}

	// A backoff rule advances the level before computing the cooldown: the
	// 3rd consecutive 429 is level 3's 16s, and the cap is reached at level 15.
	for level, want := range map[int]int{1: 4000, 2: 8000, 3: 16000, 14: 5 * 60 * 1000} {
		got := ClassifyErrorForProvider(http.StatusTooManyRequests, text, level, "kiro")
		if got.CooldownMs != want {
			t.Errorf("level %d cooldown = %d, want %d", level, got.CooldownMs, want)
		}
	}
}
