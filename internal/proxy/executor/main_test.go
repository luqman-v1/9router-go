package executor

import (
	"os"
	"testing"

	"9router/proxy/internal/providers"
)

// TestMain points the free-pi client-version refresh at a closed port for the
// whole package.
//
// ResolveFreePiClientVersion refreshes GET /client-version before it answers,
// so every test that forwards a free-pi request used to dial the live feed
// (api.freepi.ai). Its answer moves independently of this repository: the day
// the feed published `latest: 0.6.29` above the compiled
// providers.FreePiClientVersion, TestFreePiForward_SendsSessionHeadersAndLeavesBodyAlone
// started failing on an unchanged tree — and passing again would only measure
// the feed, not the code. AGENTS.md §5.C: a unit test must not reach the
// network.
//
// A closed port rather than a stub body: the refresh fails, the resolver keeps
// its previous snapshot (empty here) and falls back to the compiled constant,
// so the assertion beside it tracks whatever that constant is instead of
// pinning a second copy of the version number. Tests that need a real snapshot
// — free_pi_version_test.go — still install their own stub, and their cleanup
// restores this endpoint.
func TestMain(m *testing.M) {
	restore := providers.SetFreePiClientVersionEndpointForTesting("http://127.0.0.1:1/client-version")
	code := m.Run()
	restore()
	os.Exit(code)
}
