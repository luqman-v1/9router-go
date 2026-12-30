package guardrails

import (
	"strings"
	"testing"
)

// A frame boundary is not where a replacement begins. `remap` used to treat
// `pos <= prefix <= end` as ownership, so a change starting at a boundary was
// emitted by both adjacent frames.
func TestRemapEmitsReplacementOnce(t *testing.T) {
	tests := []struct {
		name     string
		original string
		masked   string
		spans    []int
		want     []string
	}{
		{
			name:     "change starts at a frame boundary",
			original: "abcdefSECRET",
			masked:   "abcdef[REDACTED]",
			spans:    []int{6, 6},
			want:     []string{"abcdef", "[REDACTED]"},
		},
		{
			name:     "empty first frame",
			original: "",
			masked:   "[X]",
			spans:    []int{0, 6},
			want:     []string{"", "[X]"},
		},
		{
			name:     "zero-length middle span",
			original: "abcdefgh",
			masked:   "abc[X]efgh",
			spans:    []int{3, 0, 5},
			want:     []string{"abc", "", "[X]efgh"},
		},
		{
			name:     "insertion after the last frame",
			original: "abcdef",
			masked:   "abcdef[X]",
			spans:    []int{6},
			want:     []string{"abcdef[X]"},
		},
		{
			name:     "unchanged text stays split by its spans",
			original: "abcdefg",
			masked:   "abcdefg",
			spans:    []int{3, 0, 4},
			want:     []string{"abc", "", "defg"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := remap(tt.original, tt.masked, tt.spans)
			if joined := strings.Join(got, ""); joined != tt.masked {
				t.Fatalf("joined remap = %q, want %q", joined, tt.masked)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("remap frames = %q, want %q", got, tt.want)
			}
			for i := range tt.want {
				if got[i] != tt.want[i] {
					t.Fatalf("remap frames = %q, want %q", got, tt.want)
				}
			}
		})
	}
}
