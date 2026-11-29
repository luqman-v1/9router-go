package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"runtime"
	"strings"
	"testing"

	"9router/proxy/internal/proxy"
)

// These tests pin the bound issue #1559 asks for: a client-supplied session id
// is a raw header value, and opencodeStableSessionKey retains it as a
// stable-session cache key for the full TTL. The key length must therefore be
// bounded no matter what the client sends.
//
// fails-on-base: at c67da579 TestStableSessionKeyBoundedOnClientSuppliedIDs
// fails with key length 262170 for a 256 KiB id, and
// TestStableSessionCacheHeapRetainedBounded fails with ~264 MiB retained.

func TestStableSessionKeyBoundedOnClientSuppliedIDs(t *testing.T) {
	sizes := []int{1, 36, 63, 64, 65, 127, 256, 4096, 256 * 1024}
	for _, size := range sizes {
		id := strings.Repeat("x", size)
		key := opencodeStableSessionKey(&Request{SessionID: id}, true)
		if key == "" {
			t.Fatalf("size %d: expected a stable key for a non-canonical client id", size)
		}
		if !strings.HasPrefix(key, "opencode:client:") {
			t.Fatalf("size %d: unexpected key prefix %q", size, key)
		}
		const bound = len("opencode:client:") + 64 // 64 hex chars from sha256
		if len(key) > bound {
			t.Fatalf("size %d: key length %d exceeds bound %d — client id retained verbatim", size, len(key), bound)
		}
	}
}

func TestStableSessionKeyShortIDsPassThroughUnhashed(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef" // 32 bytes, UUID-shaped
	key := opencodeStableSessionKey(&Request{SessionID: id}, true)
	want := "opencode:client:" + id
	if key != want {
		t.Fatalf("short id should pass through verbatim: got %q want %q", key, want)
	}
}

func TestStableSessionKeyHashedIDsRemainDistinctAndStable(t *testing.T) {
	a := opencodeStableSessionKey(&Request{SessionID: strings.Repeat("a", 100)}, true)
	b := opencodeStableSessionKey(&Request{SessionID: strings.Repeat("b", 100)}, true)
	if a == b {
		t.Fatal("distinct long ids must not collide into one cache key")
	}
	if a != opencodeStableSessionKey(&Request{SessionID: strings.Repeat("a", 100)}, true) {
		t.Fatal("the same long id must map to the same cache key across requests")
	}
	sum := sha256.Sum256([]byte(strings.Repeat("a", 100)))
	if !strings.HasSuffix(a, hex.EncodeToString(sum[:])) {
		t.Fatal("long id should be represented by its sha256 hex digest")
	}
}

func TestStableSessionKeyCanonicalSessionStillClientOwned(t *testing.T) {
	id := proxy.GenerateOpenCodeSessionID() // canonical form is never router-owned
	if key := opencodeStableSessionKey(&Request{SessionID: id}, true); key != "" {
		t.Fatalf("canonical ses_ id must stay client-owned, got key %q", key)
	}
}

// TestStableSessionRotationFlowWithHashedKey pins the behavior the bound must
// not break: a key built from a huge client id still mints, establishes and
// expires like any other, because all three cache entry points see the same
// bounded key.
func TestStableSessionRotationFlowWithHashedKey(t *testing.T) {
	req := &Request{SessionID: strings.Repeat("z", 4096)}
	key := opencodeStableSessionKey(req, true)

	first := proxy.StableOpenCodeSessionID(key)
	if first == "" {
		t.Fatal("expected a minted session id")
	}
	proxy.StableOpenCodeSessionID(key) // second use flips Established
	if !proxy.StableOpenCodeSessionEstablished(key, first) {
		t.Fatal("hashed key should report the session established after reuse")
	}
	if !proxy.ExpireStableOpenCodeSession(key, first) {
		t.Fatal("hashed key should expire the session it minted")
	}
	if fresh := proxy.StableOpenCodeSessionID(key); fresh == first {
		t.Fatal("after expiry a fresh session must be minted for the hashed key")
	}
}

// TestStableSessionCacheHeapRetainedBounded is the fix-side counterpart of the
// #1559 probe: after driving the cache to its 1024-entry limit with
// worst-case header-sized client ids, the retained heap must stay tiny
// because keys collapse to fixed 64-byte digests. On base this measured
// 270,462 KiB retained (~264 MiB).
//
// The measurement is a GC-bracketed HeapAlloc delta, which is only exact in a
// quiet process. The executor package's other tests leave background
// goroutines (rotation timers, relay clients) that allocate and free
// concurrently, so the delta carries noise in both directions: a negative
// delta means the ambient process freed more than this test retained and the
// bound holds trivially; a positive one can include ambient live bytes. The
// bound therefore tolerates 16 MiB of noise while still failing on base by
// more than 16x — the deterministic key-length test above is the precise pin.
func TestStableSessionCacheHeapRetainedBounded(t *testing.T) {
	runtime.GC()
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)

	const idBytes = 256 * 1024 // matches the issue probe; a header may carry ~1 MiB
	id := make([]byte, idBytes)
	for i := range id {
		id[i] = byte('a' + i%26)
	}
	base := string(id)
	const stableSessionLimit = 1024 // proxy.opencodeStableSessionLimit; kept in sync by this test's failure if the cache overflows differently
	for i := 0; i < stableSessionLimit; i++ {
		req := &Request{SessionID: fmt.Sprintf("%s-%04d", base, i)}
		proxy.StableOpenCodeSessionID(opencodeStableSessionKey(req, true))
	}

	runtime.GC()
	runtime.GC()
	runtime.ReadMemStats(&after)
	delta := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	if delta < 0 {
		delta = 0
	}
	deltaKiB := delta / 1024
	const noiseTolerantBoundKiB = 16 * 1024 // quiet-machine retention is ~180 KiB; base is ~270,000
	if deltaKiB > noiseTolerantBoundKiB {
		t.Fatalf("retained heap %d KiB exceeds the %d KiB bound — cache keys are not bounded", deltaKiB, noiseTolerantBoundKiB)
	}
	t.Logf("retained=%d KiB entries=%d (quiet-machine reference: ~180 KiB fixed, 270,462 KiB on base)", deltaKiB, stableSessionLimit)
}
