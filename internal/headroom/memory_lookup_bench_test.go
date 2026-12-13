package headroom

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func benchmarkConversation(n int, tag string) []any {
	msgs := make([]any, 0, n)
	body := fmt.Sprintf("%s payload %s", tag, strings.Repeat("x", 256))
	for i := 0; i < n; i++ {
		msgs = append(msgs, map[string]any{
			"role":    "user",
			"content": fmt.Sprintf("%s message-%d", body, i),
		})
	}
	return msgs
}

// BenchmarkMemoryStoreLookupMissesManyPrefixes is the cold shape that made the
// lookup hot: one long request sharing no prefix with the session's stored
// decisions, so every stored length has to be tested and fails.
func BenchmarkMemoryStoreLookupMissesManyPrefixes(b *testing.B) {
	const stored = 50
	m := NewMemoryStore(1, stored, time.Hour)
	for i := 1; i <= stored; i++ {
		prefix := benchmarkConversation(i, "stored")
		m.Store("bench", prefix, prefix, 0)
	}
	query := benchmarkConversation(stored+1, "query")

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, ok := m.Lookup("bench", query); ok {
			b.Fatal("unexpected prefix hit")
		}
	}
}
