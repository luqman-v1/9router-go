package tokensaver

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// dedupeReference is the Split/Join implementation the index walk replaced.
// The characterization run below requires byte-identical output on a corpus
// shaped to hit every branch: runs of 1, 2, and 3+, whitespace-equal runs,
// empty lines, trailing newlines, and an unchanged body.
func dedupeReference(s string) (string, bool) {
	lines := strings.Split(s, "\n")
	if len(lines) < 2 {
		return s, false
	}
	result := make([]string, 0, len(lines))
	changed := false
	i := 0
	for i < len(lines) {
		current := lines[i]
		trimmed := strings.TrimSpace(current)
		j := i + 1
		for j < len(lines) && (lines[j] == current || (trimmed != "" && strings.TrimSpace(lines[j]) == trimmed)) {
			j++
		}
		count := j - i
		result = append(result, current)
		if count >= 3 {
			result = append(result, fmt.Sprintf("... (repeated %d times)", count-1))
			changed = true
			i = j
		} else if count == 2 {
			result = append(result, lines[i+1])
			i = j
		} else {
			i++
		}
	}
	if !changed {
		return s, false
	}
	return strings.Join(result, "\n"), true
}

func TestDeduplicateLinesMatchesReference(t *testing.T) {
	cases := []string{
		"",
		"single line",
		"a\nb",
		"a\na",
		"a\na\na",
		"a\na\na\na",
		"a\n  \nb\n\t\na\na\na",
		"x\ny\nx\ny\n",
		"line\nline\nline\nother\nother\n",
		"trailing\n",
		"\n\n\n",
		"  spaced  \n \tspaced\t \n  spaced  \n  spaced  \n  spaced  ",
		"a\na\na\n\n\n\nb\nb\nb",
		"\u00a0a\u00a0\na\na",
		"\u2003x\nx\u2003\nx\n\u00a0x",
	}
	rng := rand.New(rand.NewSource(42))
	alphabet := []string{"", "a", "bb", "  c  ", "\t", "longer line with content 123", "\u00a0a\u00a0", "\u2003a\u2003"}
	for i := 0; i < 3000; i++ {
		var sb strings.Builder
		n := rng.Intn(30)
		for j := 0; j < n; j++ {
			sb.WriteString(alphabet[rng.Intn(len(alphabet))])
			if j < n-1 || rng.Intn(2) == 0 {
				sb.WriteByte('\n')
			}
		}
		cases = append(cases, sb.String())
	}
	for _, in := range cases {
		want, wantChanged := dedupeReference(in)
		got, gotChanged := DeduplicateLines(in)
		if got != want || gotChanged != wantChanged {
			t.Fatalf("DeduplicateLines(%q) = (%q, %v), want (%q, %v)", in, got, gotChanged, want, wantChanged)
		}
	}
}

func BenchmarkDeduplicateLines(b *testing.B) {
	var sb strings.Builder
	for i := 0; i < 4000; i++ {
		switch i % 5 {
		case 0:
			fmt.Fprintf(&sb, "entry %d: some log line with a timestamp\n", i)
		case 1:
			sb.WriteString("RepeatedHTTP500 upstream unavailable\n")
		case 2:
			sb.WriteString("  RepeatedHTTP500 upstream unavailable\n")
		case 3:
			sb.WriteString("\n")
		default:
			fmt.Fprintf(&sb, "trace id=%d span=%d done\n", i, i*7)
		}
	}
	corpus := sb.String()
	b.SetBytes(int64(len(corpus)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		DeduplicateLines(corpus)
	}
}
