package providers

import (
	"net/http"
	"testing"
)

// The generic table is the upstream decolua/9router rule set
// (open-sse/config/errorConfig.js ERROR_RULES), plus the quota family this
// repository added on top of it. Every rule in it applies to every provider,
// so a rule that is really one vendor's code does not belong here: it
// pre-empts the generic rules and silently rewrites the verdict for every
// other provider. That is how free-pi's `rate_limit_exceeded` froze Kiro's
// 429 at a flat 5s.
//
// The test pins the shape of the split, not a snapshot of the whole table:
// every provider-scoped rule lives in ProviderErrorRules, and the generic
// table holds no bare vendor code.
func TestErrorRulesKeepVendorCodesOutOfTheGenericTable(t *testing.T) {
	// Codes that only one vendor ever emits. A generic rule matching one of
	// them is the bug this split prevents. Shared vocabulary (a spent
	// balance, a rate limit) is deliberately not listed here: those are
	// generic on purpose.
	vendorCodes := []string{
		// free-pi's own hourly-cap wording (hungkevin/free-pi-cli-proxy
		// server.mjs:1057). "insufficient_quota" and "billing_error" are the
		// shared credit codes and stay generic.
		"rate_limit_exceeded",
		"creditlimitexceeded",
		"budgetlimiterror",
		"gousagelimiterror",
		"free_pi_token_expired",
		// CodeBuddy (#856)
		"11158",
		"model_not_in_plan",
		"14018",
		"11140",
	}
	for _, rule := range ErrorRules {
		for _, code := range vendorCodes {
			if rule.Text == code {
				t.Errorf("generic rule %q is a vendor code; it belongs in ProviderErrorRules", code)
			}
		}
	}
}

// Every provider-scoped rule must be reachable: the key is the canonical
// provider id the request routed to, aliases resolved before the lookup.
func TestProviderErrorRulesAreReachable(t *testing.T) {
	tests := []struct {
		provider string
		text     string
		wantCool int
	}{
		{provider: "free-pi", text: "rate_limit_exceeded", wantCool: cooldownShort},
		{provider: "free-pi", text: "creditlimitexceeded", wantCool: cooldownLong},
		{provider: "fp", text: "rate_limit_exceeded", wantCool: cooldownShort},
		{provider: "codebuddy-cn", text: "11158", wantCool: cooldownLong},
		{provider: "codebuddy-intl", text: "11158", wantCool: cooldownLong},
		{provider: "cbai", text: "11158", wantCool: cooldownLong},
		{provider: "deepseek-web", text: "refused this account", wantCool: cooldownBannedAccount},
		{provider: "antigravity", text: "disabled in this account for violation", wantCool: cooldownBannedAccount},
		{provider: "autoclaw", text: "810000", wantCool: QuotaExhaustedCooldownMs},
		{provider: "au", text: "810000", wantCool: QuotaExhaustedCooldownMs},
	}
	for _, tt := range tests {
		t.Run(tt.provider+"/"+tt.text, func(t *testing.T) {
			cls := ClassifyErrorForProvider(http.StatusTooManyRequests, tt.text, 0, tt.provider)
			if !cls.ShouldFallback {
				t.Fatalf("ShouldFallback = false, want true (cls = %+v)", cls)
			}
			if cls.CooldownMs != tt.wantCool {
				t.Errorf("CooldownMs = %d, want %d", cls.CooldownMs, tt.wantCool)
			}
		})
	}
}

// One body, one verdict per provider: a vendor code must not decide anything
// for a provider that never emits it. Every provider that does not own the
// code keeps the generic reading of the same body.
func TestVendorCodesDoNotDecideForOtherProviders(t *testing.T) {
	bodies := []string{
		`{"error":{"message":"Too many requests","code":"rate_limit_exceeded"}}`,
		`{"error":{"message":"Out of credits","code":"creditlimitexceeded"}}`,
		`{"error":{"message":"Plan restriction","code":"11158"}}`,
	}
	others := []string{"kiro", "openai", "gemini", "claude", ""}
	for _, body := range bodies {
		for _, provider := range others {
			cls := ClassifyErrorForProvider(http.StatusTooManyRequests, body, 0, provider)
			if cls.CooldownMs == cooldownShort {
				t.Errorf("provider %q got the free-pi hourly cooldown for %s", provider, body)
			}
			if cls.CooldownMs == cooldownLong && cls.NewBackoffLevel == 0 {
				t.Errorf("provider %q got a vendor quota cooldown for %s", provider, body)
			}
		}
	}
}

// The generic table's own 429 reading is upstream's: a growing backoff. The
// split must not have turned it into a flat cooldown.
func TestGeneric429KeepsUpstreamBackoff(t *testing.T) {
	cls := ClassifyErrorForProvider(http.StatusTooManyRequests, "Too many requests, please wait before trying again.", 0, "kiro")
	if !cls.ShouldFallback {
		t.Fatal("a plain 429 must fall back to the next account")
	}
	if cls.NewBackoffLevel != 1 {
		t.Errorf("NewBackoffLevel = %d, want 1", cls.NewBackoffLevel)
	}
	if cls.CooldownMs != GetQuotaCooldown(1) {
		t.Errorf("CooldownMs = %d, want %d", cls.CooldownMs, GetQuotaCooldown(1))
	}
}
