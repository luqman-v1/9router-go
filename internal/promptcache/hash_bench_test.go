package promptcache

import (
	"fmt"
	"strings"
	"testing"
)

// benchBody builds a chat-completions body with n messages of msgLen bytes
// each, in the shape the exact-prompt cache hashes once per non-streaming
// request (internal/handlers/chat/chat.go). Sizes span a one-line prompt,
// a handful of normal messages, and a long-context prompt.
func benchBody(n, msgLen int) []byte {
	var b strings.Builder
	b.WriteString(`{"model":"m","messages":[`)
	for i := 0; i < n; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"role":"user","content":"%s"}`, strings.Repeat("x", msgLen))
	}
	b.WriteString(`],"temperature":0.5}`)
	return []byte(b.String())
}

var benchSink string

// BenchmarkHashRequest covers the call-site variants: with and without the
// provider-routing steer and the X-9Router-Cache namespace.
func BenchmarkHashRequest(b *testing.B) {
	shapes := []struct {
		name string
		body []byte
	}{
		{"small", benchBody(1, 32)},
		{"typical", benchBody(8, 128)},
		{"long", benchBody(4, 16384)},
	}
	steer := []byte(`{"ignore":["deepseek"]}`)
	for _, s := range shapes {
		b.Run(s.name+"_plain", func(b *testing.B) {
			b.SetBytes(int64(len(s.body)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				key, ok := HashRequest("openai/gpt-4o-mini", s.body, nil, "")
				if !ok {
					b.Fatal("not hashable")
				}
				benchSink = key
			}
		})
		b.Run(s.name+"_steered", func(b *testing.B) {
			b.SetBytes(int64(len(s.body)))
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				key, ok := HashRequest("openai/gpt-4o-mini", s.body, steer, "tenant-a")
				if !ok {
					b.Fatal("not hashable")
				}
				benchSink = key
			}
		})
	}
}
