package tokensaver

import (
	"fmt"
	"strings"
	"testing"
)

// dedupSink prevents the compiler from eliding DeduplicateLines in alloc tests.
var dedupSink string

func TestDeduplicateLinesExactOutput(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		changed bool
	}{
		{"empty", "", "", false},
		{"single line", "a", "a", false},
		{"no newline", "a\nb", "a\nb", false},
		{"two identical", "a\na", "a\na", false},
		{"three identical", "a\na\na", "a\n... (repeated 2 times)", true},
		{"trailing newline preserved", "a\na\na\n", "a\n... (repeated 2 times)\n", true},
		{"trimmed equality keeps first line", "  x  \nx\nx\nx", "  x  \n... (repeated 3 times)", true},
		{"count two keeps exact second line", "a\nb\nb\nc\nc\nc\n", "a\nb\nb\nc\n... (repeated 2 times)\n", true},
		{"blank lines only exact-match", "\n\n\n", "\n... (repeated 3 times)", true},
		{"blank separated by text not merged", "a\n\na\n\na", "a\n\na\n\na", false},
		{"multiple runs", "a\nb\nb\nb\nc\nc\nd", "a\nb\n... (repeated 2 times)\nc\nc\nd", true},
		{"leading whitespace run", "  a\n  a\n  a\nb", "  a\n... (repeated 2 times)\nb", true},
		{"unique lines", "line1\nline2\nline3\nline4", "line1\nline2\nline3\nline4", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, changed := DeduplicateLines(tt.in)
			if got != tt.want || changed != tt.changed {
				t.Errorf("DeduplicateLines(%q) = (%q, %v), want (%q, %v)", tt.in, got, changed, tt.want, tt.changed)
			}
		})
	}
}

func TestDeduplicateLinesNoAllocation(t *testing.T) {
	unique := make([]string, 0, 4000)
	for i := 0; i < 4000; i++ {
		unique = append(unique, fmt.Sprintf("line %d: unique content here", i))
	}
	noDup := strings.Join(unique, "\n")

	parts := []string{"info: started", "info: started", "info: started", "progress", "done", "done", "done", "warn"}
	rep := make([]string, 0, 4000)
	for i := 0; i < 500; i++ {
		rep = append(rep, parts...)
	}
	withDup := strings.Join(rep, "\n")

	noDupAllocs := testing.AllocsPerRun(20, func() { dedupSink, _ = DeduplicateLines(noDup) })
	if noDupAllocs != 0 {
		t.Errorf("no-duplicate input allocated %v times, want 0", noDupAllocs)
	}
	withDupAllocs := testing.AllocsPerRun(20, func() { dedupSink, _ = DeduplicateLines(withDup) })
	if withDupAllocs > 2 {
		t.Errorf("duplicate input allocated %v times, want <= 2", withDupAllocs)
	}
}
