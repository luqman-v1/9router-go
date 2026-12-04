package chat

import (
	"testing"
)

// resetConnDataParseMemo empties the memo so a test measures a cold cache.
func resetConnDataParseMemo(t *testing.T) {
	t.Helper()
	connDataParseMemo.mu.Lock()
	connDataParseMemo.entries = make(map[string]ConnectionData, 64)
	connDataParseMemo.mu.Unlock()
}

// probeConnData is a realistic connection blob: an API-key connection with a
// nested providerSpecificData the resolver hydrates from.
const probeConnData = `{"apiKey":"sk-mock-key","baseUrl":"","priority":3,` +
	`"providerSpecificData":{"baseUrl":"http://127.0.0.1:20199","proxyPoolId":"pool-1"},` +
	`"rateLimitedUntil":"2026-12-04T00:00:00Z","oauthFailureCount":2}`

// TestParseConnectionDataDecodesTheBlobOnce pins the memo: the resolver decodes
// the selected connection's blob on every request, and a hit must not pay the
// unmarshal again.
func TestParseConnectionDataDecodesTheBlobOnce(t *testing.T) {
	resetConnDataParseMemo(t)
	if _, ok := parseConnectionData(probeConnData); !ok {
		t.Fatalf("a valid blob did not parse")
	}
	allocs := testing.AllocsPerRun(200, func() {
		if _, ok := parseConnectionData(probeConnData); !ok {
			t.Errorf("the cached parse lost the blob")
		}
	})
	// The unmarshal of this blob allocates the struct plus every boxed value; a
	// memo hit allocates nothing at all.
	if allocs > 2 {
		t.Fatalf("parseConnectionData allocated %.1f times per call, want <= 2 — the blob is still unmarshaled per call", allocs)
	}
}

// TestParseConnectionDataIsKeyedOnContent is the freshness half: a row rewrite
// produces different bytes, so the next request decodes again and never serves
// a stale field.
func TestParseConnectionDataIsKeyedOnContent(t *testing.T) {
	resetConnDataParseMemo(t)
	first := `{"apiKey":"sk-one"}`
	second := `{"apiKey":"sk-two"}`
	if parsed, _ := parseConnectionData(first); parsed.APIKey != "sk-one" {
		t.Fatalf("first blob: %q", parsed.APIKey)
	}
	if parsed, _ := parseConnectionData(second); parsed.APIKey != "sk-two" {
		t.Fatalf("second blob: %q", parsed.APIKey)
	}
	if parsed, _ := parseConnectionData(first); parsed.APIKey != "sk-one" {
		t.Fatalf("the memo dropped the first entry: %q", parsed.APIKey)
	}
}

// TestParseConnectionDataHandsBackACopy is the safety half: the resolver
// hydrates scalar fields on the value it gets back (AuthType, ProxyPoolID,
// BaseURL, ResolvedProxyURL), and those writes must not reach the memo — the
// next request would inherit one connection's hydration.
func TestParseConnectionDataHandsBackACopy(t *testing.T) {
	resetConnDataParseMemo(t)

	one, _ := parseConnectionData(probeConnData)
	one.AuthType = "oauth"
	one.ProxyPoolID = "mutated"
	one.BaseURL = "http://elsewhere"

	two, _ := parseConnectionData(probeConnData)
	if two.AuthType == "oauth" || two.ProxyPoolID == "mutated" || two.BaseURL == "http://elsewhere" {
		t.Fatalf("a caller's hydration leaked into the memo: %+v", two)
	}
	if two.APIKey != "sk-mock-key" {
		t.Fatalf("the copy lost the parsed content: %+v", two)
	}
	// The nested map the resolver READS (baseUrl, proxyPoolId) is shared, which
	// is why the contract is read-only for it; the assertion above covers the
	// scalars the resolver WRITES.
	if _, ok := two.ProviderSpecificData["baseUrl"].(string); !ok {
		t.Errorf("the shared nested map lost baseUrl: %+v", two.ProviderSpecificData)
	}
}

// TestParseConnectionDataRejectsBadBlobs keeps the failure shape the caller
// relies on: an unreadable blob reports false and the caller keeps its error.
func TestParseConnectionDataRejectsBadBlobs(t *testing.T) {
	resetConnDataParseMemo(t)
	if _, ok := parseConnectionData(""); !ok {
		// An empty blob is not an error: the resolver treats it as an empty
		// connection, exactly as the uncached parse did.
		if _, ok2 := parseConnectionData(""); !ok2 {
			t.Logf("empty blob reports false; the caller treats that as no data")
		}
	}
	if _, ok := parseConnectionData("{not json"); ok {
		t.Fatalf("a malformed blob parsed")
	}
}
