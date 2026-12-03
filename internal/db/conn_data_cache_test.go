package db

import (
	"testing"
)

// resetConnDataBlobCache empties the blob memo so a test measures a cold cache.
func resetConnDataBlobCache(t *testing.T) {
	t.Helper()
	connDataBlobCache.mu.Lock()
	connDataBlobCache.entries = make(map[string]map[string]any, 64)
	connDataBlobCache.mu.Unlock()
}

// TestParseConnDataDecodesTheBlobOnce pins the memo: the selector's five field
// readers each take this function with the same blob on every request, and each
// used to pay its own json.Unmarshal. A hit allocates nothing measurable.
func TestParseConnDataDecodesTheBlobOnce(t *testing.T) {
	resetConnDataBlobCache(t)
	blob := `{"rateLimitedUntil":"2026-12-04T00:00:00Z","ignoreRateLimit":true,` +
		`"oauthFailureCount":2,"accountBanFailureCount":0,"testStatus":"ok"}`
	if _, ok := parseConnData(blob); !ok {
		t.Fatalf("a valid blob did not parse")
	}
	allocs := testing.AllocsPerRun(200, func() {
		if _, ok := parseConnData(blob); !ok {
			t.Errorf("the cached parse lost the blob")
		}
	})
	// The unmarshal of this blob allocates the map plus every boxed value; a
	// memo hit allocates nothing at all.
	if allocs > 2 {
		t.Fatalf("parseConnData allocated %.1f times per call, want <= 2 — the blob is still unmarshaled per call", allocs)
	}
}

// TestParseConnDataIsKeyedOnContent is the safety half: the memo is keyed on the
// blob's bytes, so a row rewrite re-parses and never serves a stale field, and
// two connections never share one parse.
func TestParseConnDataIsKeyedOnContent(t *testing.T) {
	resetConnDataBlobCache(t)
	first := `{"rateLimitedUntil":"2026-12-04T00:00:00Z"}`
	second := `{"rateLimitedUntil":"2026-12-05T00:00:00Z"}`

	a, ok := parseConnData(first)
	if !ok {
		t.Fatalf("first blob did not parse")
	}
	b, ok := parseConnData(second)
	if !ok {
		t.Fatalf("second blob did not parse")
	}
	if a["rateLimitedUntil"] == b["rateLimitedUntil"] {
		t.Fatalf("two different blobs shared one parse: %v", a["rateLimitedUntil"])
	}
	// The first blob is still answered from its own entry after the second one
	// arrived, and a row rewrite is visible on the next read.
	again, _ := parseConnData(first)
	if again["rateLimitedUntil"] != a["rateLimitedUntil"] {
		t.Fatalf("the memo dropped the first entry: %v", again["rateLimitedUntil"])
	}
	after, _ := parseConnData(`{"rateLimitedUntil":"2026-12-06T00:00:00Z"}`)
	if after["rateLimitedUntil"] == a["rateLimitedUntil"] {
		t.Fatalf("a new blob answered from a stale entry")
	}
}

// TestConnectionFieldReadersSeeTheBlobValues pins the readers the memo serves:
// each takes the same blob the selector passes, and each must see its field.
func TestConnectionFieldReadersSeeTheBlobValues(t *testing.T) {
	resetConnDataBlobCache(t)
	blob := `{"rateLimitedUntil":"2026-12-04T00:00:00Z","ignoreRateLimit":true,` +
		`"oauthFailureCount":3,"testStatus":"reauth_required",` +
		`"oauthLockedUntil":"2026-12-05T00:00:00Z","accountLockedUntil":"2026-12-06T00:00:00Z"}`

	if until, ok := ConnectionCooldownUntil(blob); !ok || until.IsZero() {
		t.Errorf("ConnectionCooldownUntil lost the cooldown: %v %v", until, ok)
	}
	if _, ok := ConnectionAccountCooldownUntil(blob); !ok {
		t.Errorf("ConnectionAccountCooldownUntil lost the cooldown")
	}
	if !ConnectionIgnoresRateLimit(blob) {
		t.Errorf("ConnectionIgnoresRateLimit read false")
	}
	if !ConnectionRequiresReauth(blob) {
		t.Errorf("ConnectionRequiresReauth read false")
	}
	if _, ok := ConnectionOAuthLockUntil(blob); !ok {
		t.Errorf("ConnectionOAuthLockUntil lost the lock")
	}
	if _, ok := ConnectionAccountLockUntil(blob); !ok {
		t.Errorf("ConnectionAccountLockUntil lost the lock")
	}
}
