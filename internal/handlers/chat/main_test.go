package chat

import (
	"os"

	"9router/proxy/internal/modelbreaker"
	"testing"

	"9router/proxy/internal/testnet"
)

// ALLOW_PRIVATE_NETWORKING lets the handler tests reach their own httptest
// servers; testnet.Seal keeps those servers the only reachable destination.
//
// Usage writes run inline in this suite: the tests read usage rows straight
// after the response, and the async writer's own tests opt out explicitly and
// flush.
func TestMain(m *testing.M) {
	os.Setenv("ALLOW_PRIVATE_NETWORKING", "true")
	testnet.Seal()
	SetUsageWritesSynchronousForTest(true)
	// The per-model breaker is package-global state: a test that records
	// failures would otherwise leave the pair cooling for the timing-sensitive
	// combo tests that follow.
	modelbreaker.ResetAll()
	os.Exit(m.Run())
}
