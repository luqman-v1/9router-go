package oauth

import "testing"

// TestGoogleAiPlanHasARefresher pins the DPoP-bound refresh registration:
// without it a stored google-ai-plan connection expires and never renews,
// because the plan's token endpoint refuses a proof-less refresh.
func TestGoogleAiPlanHasARefresher(t *testing.T) {
	RegisterAll()
	if Get("google-ai-plan") == nil {
		t.Fatal("google-ai-plan has no OAuth refresher: its DPoP-bound refresh token can never be redeemed")
	}
}
