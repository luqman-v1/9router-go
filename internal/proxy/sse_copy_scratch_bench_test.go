package proxy

import (
	"io"
	"net/http/httptest"
	"testing"
)

// fixedChunkReader replays a payload in fixed-size reads, so lines straddle
// read boundaries — the shape every real upstream TLS stream has.
type fixedChunkReader struct {
	data []byte
	off  int
	n    int
}

func (r *fixedChunkReader) Read(p []byte) (int, error) {
	if r.off >= len(r.data) {
		return 0, io.EOF
	}
	n := r.n
	if n > len(p) {
		n = len(p)
	}
	if r.off+n > len(r.data) {
		n = len(r.data) - r.off
	}
	copy(p[:n], r.data[r.off:r.off+n])
	r.off += n
	return n, nil
}

// BenchmarkSSECopySplitReads measures the hot relay shape: events split across
// reads, so every read pays the pending-join, and the terminal-scan window
// stays active for the whole stream (hasTerminal latches only at the end).
func BenchmarkSSECopySplitReads(b *testing.B) {
	payload := genSSE(2000)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		rec := httptest.NewRecorder()
		err := SSECopyFormat(rec, &fixedChunkReader{data: payload, n: 113}, rec, SSEFormatOpenAI, func([]byte) {})
		if err != nil {
			b.Fatal(err)
		}
	}
}
