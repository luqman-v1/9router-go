package translator

import "strings"

// toolArgBufferAppend returns the builder for idx, creating it on first use,
// and appends chunk. A *strings.Builder keeps accumulation amortized linear
// (CLIProxyAPI codex_claude_response.go updateCodexFunctionCallArguments,
// main c5e4a6d6); the old `map[int]string` + `+=` was O(N^2).
func toolArgBufferAppend(bufs map[int]*strings.Builder, idx int, chunk string) *strings.Builder {
	b, ok := bufs[idx]
	if !ok {
		b = &strings.Builder{}
		bufs[idx] = b
	}
	b.WriteString(chunk)
	return b
}

// toolArgBufferString reads the buffered arguments for idx, or "" when none
// were written. The read is O(1) in the number of chunks.
func toolArgBufferString(bufs map[int]*strings.Builder, idx int) string {
	if b, ok := bufs[idx]; ok {
		return b.String()
	}
	return ""
}
