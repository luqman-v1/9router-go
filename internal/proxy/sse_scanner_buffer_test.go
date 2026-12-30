package proxy

import (
	"bytes"
	"runtime"
	"testing"
)

// TestScanStreamDoesNotAllocateScannerBufferPerCall pins the pooled scanner
// buffer. Without the pool every scan allocated a fresh 64KB buffer, and the
// translated lanes pay one scan per relayed stream (usage re-scans pay more),
// so the gateway churned megabytes per second of stream traffic and ran the
// GC every couple of dozen streams. Steady-state bytes per call must stay far
// below one buffer.
func TestScanStreamDoesNotAllocateScannerBufferPerCall(t *testing.T) {
	payload := genSSE(8)
	var sink int
	scan := func() {
		_ = ScanStream(bytes.NewReader(payload), func(p []byte) { sink += len(p) })
	}

	// Warm the pool first so the measurement sees the steady state, not the
	// cold-cache path.
	for range 8 {
		scan()
	}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	const runs = 2000
	for range runs {
		scan()
	}
	runtime.ReadMemStats(&after)

	perCall := float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
	// Half the buffer: the pool is drained by every GC, so a steady-state
	// average still sees a few fresh buffers per 2000 calls (the race build
	// drains it more often still — measured 16.9KB there). What the threshold
	// rules out is the 64KB being allocated on *every* call, which is 65,617
	// bytes per call on main.
	const maxPerCall = 32 * 1024
	if perCall > maxPerCall {
		t.Fatalf("ScanStream allocated %.0f bytes per call, want < %d — the 64KB scanner buffer is still allocated per call", perCall, maxPerCall)
	}
	_ = sink
}
