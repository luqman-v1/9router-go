package providers

import "testing"

// Quota wording the generic rules table missed (upstream decolua/9router#89cc5698):
// the per-minute cap phrasings arrive on statuses with no rule of their own
// (413 is one), and the OpenAI-family "exceeded your current quota" had no
// quota verdict. Both failed through with no cooldown and no rotation.
//
// `rate_limit_exceeded` is deliberately absent: it is free-pi's own spelling,
// and the vendor-code scope invariant (TestErrorRulesKeepVendorCodesOutOfTheGenericTable)
// keeps it in ProviderErrorRules. Any provider that emits it needs the same
// scoped decision rather than a generic row.
func TestGenericRulesCoverQuotaWording(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		wantFallback bool
		wantBackoff  bool
		wantCooldown int
	}{
		{
			name: "413 tokens per minute backs off", status: 413,
			body:         `{"error":{"message":"Limit 30000, Used 30000, tokens per minute. Please try again later."}}`,
			wantFallback: true, wantBackoff: true,
		},
		{
			name: "413 requests per minute backs off", status: 413,
			body:         `{"error":{"message":"Your account has reached the requests per minute limit."}}`,
			wantFallback: true, wantBackoff: true,
		},
		{
			name: "exceeded your current quota parks for the quota cooldown", status: 429,
			body:         `{"error":{"message":"You exceeded your current quota, please check your plan and billing details."}}`,
			wantFallback: true, wantCooldown: QuotaExhaustedCooldownMs,
		},
		{
			name: "insufficient points parks for the quota cooldown", status: 403,
			body:         `{"error":{"message":"Insufficient points"}}`,
			wantFallback: true, wantCooldown: QuotaExhaustedCooldownMs,
		},
		{
			name: "insufficient_points code parks for the quota cooldown", status: 402,
			body:         `{"error":{"code":"insufficient_points","message":"Insufficient points"}}`,
			wantFallback: true, wantCooldown: QuotaExhaustedCooldownMs,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cls := ClassifyError(tc.status, tc.body, 0)
			if cls.ShouldFallback != tc.wantFallback {
				t.Errorf("ShouldFallback = %v, want %v", cls.ShouldFallback, tc.wantFallback)
			}
			if tc.wantBackoff && cls.NewBackoffLevel == 0 {
				t.Errorf("NewBackoffLevel = 0, want a re-armed backoff")
			}
			if tc.wantCooldown != 0 && cls.CooldownMs != tc.wantCooldown {
				t.Errorf("CooldownMs = %d, want %d", cls.CooldownMs, tc.wantCooldown)
			}
		})
	}
}

// Reconciliation: free-pi's insufficient_quota lock is shorter than the generic
// quota cooldown, and provider rules are consulted first — the generic row
// above must not rewrite it. Its own `rate_limit_exceeded` spelling likewise
// stays provider-scoped by the vendor-code invariant.
func TestProviderScopedQuotaRulesStillWin(t *testing.T) {
	cls := ClassifyErrorForProvider(429, `{"error":{"code":"insufficient_quota","message":"You exceeded your current quota."}}`, 0, "free-pi")
	if cls.CooldownMs != cooldownLong {
		t.Errorf("free-pi insufficient_quota = %+v, want the 2m lock, not the generic quota cooldown", cls)
	}
	cls = ClassifyErrorForProvider(429, `{"code":"rate_limit_exceeded","message":"Hourly request limit reached."}`, 0, "free-pi")
	if cls.CooldownMs != cooldownShort || cls.NewBackoffLevel != 0 {
		t.Errorf("free-pi hourly cap = %+v, want the short fixed lock", cls)
	}
}

// The 413 status has no rule of its own: a 413 the wording does not describe
// must still earn no verdict, so the text rules above are what carry it.
func TestStatus413HasNoRuleOfItsOwn(t *testing.T) {
	cls := ClassifyError(413, "something else entirely", 0)
	if cls.ShouldFallback {
		t.Errorf("an unmatched 413 now falls back: %+v — the wording must carry the verdict", cls)
	}
}
