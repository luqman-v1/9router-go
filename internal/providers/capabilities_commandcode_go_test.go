package providers

import "testing"

// TestGetCapabilitiesDetailForModel_CommandCodeGo pins the Command Code Go
// short-circuit: same enforced limits and effort-based thinking as the /alpha
// lane, vision following the text-only denylist, and the same answer under the
// provider id and its uiAlias (cmc-go).
func TestGetCapabilitiesDetailForModel_CommandCodeGo(t *testing.T) {
	tests := []struct {
		name          string
		provider      string
		model         string
		wantVision    bool
		wantContext   int
		wantMaxOutput int
	}{
		{
			name: "text-only deepseek pro", provider: "commandcode-go", model: "deepseek/deepseek-v4-pro",
			wantVision: false, wantContext: 1000000, wantMaxOutput: 200000,
		},
		{
			name: "vision-capable kimi code", provider: "commandcode-go", model: "moonshotai/Kimi-K2.7-Code",
			wantVision: true, wantContext: 1000000, wantMaxOutput: 200000,
		},
		{
			name: "uiAlias resolves to the same block", provider: "cmc-go", model: "deepseek/deepseek-v4-pro",
			wantVision: false, wantContext: 1000000, wantMaxOutput: 200000,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			InvalidateCapabilitiesCache()
			got := GetCapabilitiesDetailForModel(tt.provider, tt.model)
			if got.Vision != tt.wantVision {
				t.Errorf("Vision = %v, want %v", got.Vision, tt.wantVision)
			}
			if !got.Reasoning {
				t.Error("Reasoning = false, want true")
			}
			if got.ThinkingFormat == nil || *got.ThinkingFormat != "commandcode" {
				t.Errorf("ThinkingFormat = %v, want commandcode", got.ThinkingFormat)
			}
			if got.ContextWindow != tt.wantContext {
				t.Errorf("ContextWindow = %d, want %d", got.ContextWindow, tt.wantContext)
			}
			if got.MaxOutput != tt.wantMaxOutput {
				t.Errorf("MaxOutput = %d, want %d", got.MaxOutput, tt.wantMaxOutput)
			}
		})
	}
}

// TestIsCommandCodeGoProvider pins that only the new provider's own id and
// alias match: no sibling Command Code provider may be routed here (§3).
func TestIsCommandCodeGoProvider(t *testing.T) {
	tests := []struct {
		provider string
		want     bool
	}{
		{provider: "commandcode-go", want: true},
		{provider: "cmc-go", want: true},
		{provider: " CMC-GO ", want: true},
		{provider: "commandcode", want: false},
		{provider: "cmc", want: false},
		{provider: "commandcode-goat", want: false},
		{provider: "cmc-goat", want: false},
		{provider: "", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			if got := isCommandCodeGoProvider(tt.provider); got != tt.want {
				t.Errorf("isCommandCodeGoProvider(%q) = %v, want %v", tt.provider, got, tt.want)
			}
		})
	}
}
