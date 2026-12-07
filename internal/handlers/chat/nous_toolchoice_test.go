package chat

import "testing"

// TestNousAutoToolChoiceModel pins the allowlist for the nous forced-pin
// downgrade: only stealth/tinsel-alpha is known to answer a forced or
// hosted tool_choice with a hard 400, so the relaxation must not widen to
// sibling nous models or other providers serving the same model id.
func TestNousAutoToolChoiceModel(t *testing.T) {
	tests := []struct {
		name     string
		provider string
		model    string
		want     bool
	}{
		{name: "tinsel-alpha on nous", provider: "nous", model: "stealth/tinsel-alpha", want: true},
		{name: "tinsel-alpha under ns alias", provider: "ns", model: "stealth/tinsel-alpha", want: true},
		{name: "routed nous prefix stripped", provider: "nous", model: "nous/stealth/tinsel-alpha", want: true},
		{name: "sibling stealth model untouched", provider: "nous", model: "stealth/missingno"},
		{name: "other nous model untouched", provider: "nous", model: "meituan/longcat-2.0:free"},
		{name: "same model id on another provider untouched", provider: "openrouter", model: "stealth/tinsel-alpha"},
		{name: "empty model", provider: "nous", model: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := nousAutoToolChoiceModel(tt.provider, tt.model); got != tt.want {
				t.Errorf("nousAutoToolChoiceModel(%q, %q) = %v, want %v", tt.provider, tt.model, got, tt.want)
			}
		})
	}
}
