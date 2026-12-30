package headroom

import (
	"testing"
)

func TestPrefixHashesMatchPrefixHash(t *testing.T) {
	prefix := []any{
		msg("user", "hello"),
		map[string]any{"z": 1.5, "role": "assistant", "content": []any{"a", "b"}},
		map[string]any{"content": "three"},
		[]any{float64(1), "two"},
		map[string]any{"nested": map[string]any{"k": "v"}},
	}

	for n := 0; n <= len(prefix); n++ {
		want := PrefixHash(prefix[:n])
		got := prefixHashes(prefix, []int{n})
		if got[n] != want {
			t.Fatalf("prefixHashes(len=%d)[%d] = %q, want %q", n, n, got[n], want)
		}
	}

	lengths := []int{5, 1, 3, 9, -2}
	want := map[int]string{
		1: PrefixHash(prefix[:1]),
		3: PrefixHash(prefix[:3]),
		5: PrefixHash(prefix[:5]),
	}
	got := prefixHashes(prefix, lengths)
	for n, expected := range want {
		if got[n] != expected {
			t.Fatalf("prefixHashes(%v)[%d] = %q, want %q", lengths, n, got[n], expected)
		}
	}
	if _, ok := got[9]; ok {
		t.Fatalf("prefixHashes returned a hash for a length longer than the prefix")
	}
	if got := prefixHashes(prefix, nil); got != nil {
		t.Fatalf("prefixHashes(nil) = %v, want nil", got)
	}
}
