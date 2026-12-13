package chat

import "testing"

// Pool and combo members keep the operator-facing alias (kr/… for kiro), but
// the capability tables are keyed by provider id. An unresolved alias slips
// through only when a generic pattern row happens to match the model name.
func TestModelSatisfiesHardResolvesProviderAlias(t *testing.T) {
	tests := []struct {
		name  string
		entry string
		want  bool
	}{
		{"canonical kiro auto", "kiro/auto", true},
		{"aliased kiro auto", "kr/auto", true},
		{"aliased kiro catalog model", "kr/gpt-5.6-sol", true},
		{"unknown provider resolves to itself", "nope/gpt-5.6-sol", true},
		{"text-only model", "kiro/does-not-exist", false},
		{"combo name carries no caps", "my-combo", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := modelSatisfiesHard(tt.entry, []string{"vision"}); got != tt.want {
				t.Fatalf("modelSatisfiesHard(%q, vision) = %v, want %v", tt.entry, got, tt.want)
			}
		})
	}
}
