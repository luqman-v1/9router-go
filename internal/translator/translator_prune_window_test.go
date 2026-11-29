package translator

import (
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// resetPruneState restores the prune machinery to production defaults and
// clears the per-session maps, so tests do not leak state into each other.
func resetPruneState(t *testing.T) {
	t.Helper()
	prevInterval, prevLast := pruneInterval, lastPruneAt
	t.Cleanup(func() {
		pruneInterval, lastPruneAt = prevInterval, prevLast
		statesMu.Lock()
		states = make(map[string]*StreamState)
		pendingJSON = make(map[string]pendingFragment)
		promptEstimates = make(map[string]promptEstimate)
		statesMu.Unlock()
	})
	statesMu.Lock()
	states = make(map[string]*StreamState)
	pendingJSON = make(map[string]pendingFragment)
	promptEstimates = make(map[string]promptEstimate)
	lastPruneAt = time.Time{}
	statesMu.Unlock()
}

// seedAgedSessions fills the state map with n sessions idle past the 10-minute
// staleness bound, plus nothing else; the caller keeps its own live session.
func seedAgedSessions(t *testing.T, n int) {
	t.Helper()
	keys := make([]string, n)
	for i := range keys {
		keys[i] = NewSessionKey("aged")
		SeedStreamState(keys[i], "claude-3-5-sonnet")
	}
	// Age only after the whole batch is seeded: SeedStreamState itself prunes
	// unconditionally, so aging inside the loop would let the next seed call
	// drop the session aged a moment ago.
	statesMu.Lock()
	for _, k := range keys {
		states[k].CreatedAt = time.Now().Add(-11 * time.Minute)
	}
	statesMu.Unlock()
}

// TestPruneThrottledOnChunkPath pins the #1629 fix: with >=50 live sessions,
// a chunk must NOT trigger a full-map prune while the window is fresh, and
// must run exactly one prune when the window has elapsed.
func TestPruneThrottledOnChunkPath(t *testing.T) {
	resetPruneState(t)
	live := NewSessionKey("live")
	SeedStreamState(live, "claude-3-5-sonnet")

	seedAgedSessions(t, 60)

	// Setup calls (SeedStreamState) prune unconditionally and consume the
	// window, so the test drives the window state directly instead of
	// depending on seeding order.
	statesMu.Lock()
	lastPruneAt = time.Now().Add(-pruneInterval - time.Second)
	statesMu.Unlock()

	chunk := []byte(`{"id":"chatcmpl-x","choices":[{"index":0,"delta":{"content":"a"}}]}`)
	if _, err := TranslateOpenAIToClaudeStreamSession(live, chunk); err != nil {
		t.Fatal(err)
	}
	statesMu.Lock()
	remaining := len(states)
	_, liveSurvived := states[live]
	statesMu.Unlock()
	if remaining != 1 || !liveSurvived {
		t.Fatalf("first chunk with elapsed window should prune aged sessions: remaining=%d liveSurvived=%v", remaining, liveSurvived)
	}

	// Second round: aged sessions re-seeded, but the window was just consumed
	// by the chunk's prune above. The chunk path must throttle and leave them
	// alone until the window elapses.
	seedAgedSessions(t, 60)
	if _, err := TranslateOpenAIToClaudeStreamSession(live, chunk); err != nil {
		t.Fatal(err)
	}
	statesMu.Lock()
	remaining = len(states)
	statesMu.Unlock()
	if remaining != 61 {
		t.Fatalf("chunk within the window must not prune: remaining=%d want 61", remaining)
	}

	// The tail path (once per stream, not per chunk) still prunes
	// unconditionally — that guarantee is unchanged.
	ClearStreamState(live)
	statesMu.Lock()
	remaining = len(states)
	statesMu.Unlock()
	if remaining != 0 {
		t.Fatalf("tail path must still prune unconditionally: remaining=%d", remaining)
	}
}

// TestRetainedFragmentOwnsItsBytes pins the retention contract the #1629 copy
// reduction must keep: a truncated fragment stored in pendingJSON must not
// alias the caller's buffer. The scanner reuses its buffer across lines
// (bufio.Scanner documents Bytes() as invalid after the next Scan), so base's
// zero-copy raw-JSON branch corrupted retained fragments.
//
// fails-on-base: at c67da579 this test fails with "unmarshal stream chunk"
// because the join sees the mutated bytes.
func TestRetainedFragmentOwnsItsBytes(t *testing.T) {
	resetPruneState(t)
	key := NewSessionKey("frag")

	// A raw-JSON payload (production shape: ScanStream hands the payload
	// without the "data:" prefix) cut mid-string: the truncated-fragment path.
	part1 := []byte(`{"id":"chatcmpl-f","choices":[{"index":0,"delta":{"content":"hel`)
	if _, err := TranslateOpenAIToClaudeStreamSession(key, part1); err != nil {
		t.Fatalf("truncated fragment must be retained silently, got %v", err)
	}

	// Simulate the scanner handing the same underlying buffer to the next
	// line: bufio.Scanner reuses its buffer, so a retained fragment that
	// aliases it is corrupted before the continuation arrives.
	for i := range part1 {
		part1[i] = ' '
	}

	part2 := []byte(`lo"}}]}`)
	out, err := TranslateOpenAIToClaudeStreamSession(key, part2)
	if err != nil {
		t.Fatalf("continuation must join with the intact fragment, got %v", err)
	}
	if !strings.Contains(string(out), "hello") {
		t.Fatalf("joined fragment lost data: %q", string(out))
	}
}

// BenchmarkTranslateChunk mirrors the base-branch benchmark (same 200-session
// shape) so the before/after comparison stays apples-to-apples.
func BenchmarkTranslateChunk(b *testing.B) {
	const sessions = 200
	keys := make([]string, sessions)
	for i := range keys {
		keys[i] = NewSessionKey("bench")
		SeedStreamState(keys[i], "claude-3-5-sonnet")
	}
	chunk := []byte(`{"id":"chatcmpl-bench","object":"chat.completion.chunk","created":1700000000,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"tok"},"finish_reason":null}]}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		key := keys[i%sessions]
		if _, err := TranslateOpenAIToClaudeStreamSession(key, chunk); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkTranslateChunkParallel is the negative-scaling probe from #1629.
func BenchmarkTranslateChunkParallel(b *testing.B) {
	const sessions = 200
	keys := make([]string, sessions)
	for i := range keys {
		keys[i] = NewSessionKey("benchp")
		SeedStreamState(keys[i], "claude-3-5-sonnet")
	}
	var counter atomic.Uint64
	chunk := []byte(`{"id":"chatcmpl-bench","object":"chat.completion.chunk","created":1700000000,"model":"gpt-test","choices":[{"index":0,"delta":{"content":"tok"},"finish_reason":null}]}`)
	b.ReportAllocs()
	b.ResetTimer()
	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			n := counter.Add(1)
			if _, err := TranslateOpenAIToClaudeStreamSession(keys[n%sessions], chunk); err != nil {
				b.Fatal(err)
			}
		}
	})
}
