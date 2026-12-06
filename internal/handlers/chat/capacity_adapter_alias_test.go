package chat

import "testing"

func TestModelSatisfiesHard_ResolvesProviderAliasAndKiroAuto(t *testing.T) {
	cases := []struct {
		name  string
		entry string
		hard  []string
		want  bool
	}{
		{
			name:  "canonical kiro/auto satisfies vision",
			entry: "kiro/auto",
			hard:  []string{"vision"},
			want:  true,
		},
		{
			name:  "alias kr/auto resolves to kiro and satisfies vision",
			entry: "kr/auto",
			hard:  []string{"vision"},
			want:  true,
		},
		{
			name:  "alias kr/gpt-5.6-sol resolves to kiro table entry and satisfies vision",
			entry: "kr/gpt-5.6-sol",
			hard:  []string{"vision"},
			want:  true,
		},
		{
			name:  "unknown alias with plain model still does not satisfy vision",
			entry: "unknown-alias/plain-text-model",
			hard:  []string{"vision"},
			want:  false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := modelSatisfiesHard(tc.entry, tc.hard); got != tc.want {
				t.Fatalf("modelSatisfiesHard(%q, %v) = %v, want %v", tc.entry, tc.hard, got, tc.want)
			}
		})
	}
}
