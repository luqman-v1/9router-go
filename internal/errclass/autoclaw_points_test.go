package errclass

import "testing"

// AutoClaw's spent-bucket refusal speaks points, not credits:
// "Insufficient points" (business code 810000 upstream). Neither the
// prose table nor the structured-code list knew the word, so a 403
// carrying it classified as an auth failure and a 400 carrying the
// structured code stayed request-scoped — the drained account kept
// being dialled every cooldown instead of parking as quota-exhausted.
func TestAutoclawInsufficientPointsClassification(t *testing.T) {
	tests := []struct {
		name        string
		code        int
		message     string
		wantKind    Kind
		wantScope   Scope
		wantPhrases bool
	}{
		{
			name: "403 insufficient points is quota-exhausted account-scoped",
			code: 403, message: "Insufficient points",
			wantKind: KindQuotaExhausted, wantScope: ScopeAccount, wantPhrases: true,
		},
		{
			name: "400 structured insufficient_points admits the quota reading",
			code: 400, message: "insufficient_points",
			wantKind: KindQuotaExhausted, wantScope: ScopeAccount,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := ClassifyDetail("", tt.code, "", tt.message)
			if c.Kind != tt.wantKind {
				t.Errorf("Kind = %q, want %q", c.Kind, tt.wantKind)
			}
			if c.EffectiveScope() != tt.wantScope {
				t.Errorf("Scope = %q, want %q", c.EffectiveScope(), tt.wantScope)
			}
			if tt.wantPhrases && !LooksLikeCreditsExhausted(tt.message) {
				t.Errorf("LooksLikeCreditsExhausted(%q) = false, want true", tt.message)
			}
		})
	}
	if !LooksLikeCreditErrorCode([]byte(`{"error":{"code":"insufficient_points","message":"Insufficient points"}}`)) {
		t.Error("LooksLikeCreditErrorCode(insufficient_points) = false, want true")
	}
	if !LooksLikeCreditErrorCodeString("insufficient_points") {
		t.Error("LooksLikeCreditErrorCodeString(insufficient_points) = false, want true")
	}
}
