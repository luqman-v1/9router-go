package proxy

import (
	"net/http"
	"testing"
	"time"

	"9router/proxy/internal/constants"
)

// TestWithResponseHeaderTimeoutReachesLeafThroughWrappers proves the override
// clones every *http.Transport leaf through the known wrappers and keeps each
// wrapper's policy marker: a strict pool still refuses the direct replay and a
// relay keeps its target while the header deadline is bounded.
func TestWithResponseHeaderTimeoutReachesLeafThroughWrappers(t *testing.T) {
	t.Setenv(constants.MiniMaxCodeResponseHeaderTimeoutEnv, "200")
	leaf := &http.Transport{ResponseHeaderTimeout: 2 * time.Minute}

	fb := NewFallbackTransport(leaf).(*FallbackTransport)
	gotFB := WithResponseHeaderTimeout(fb, "minimax-code").(*FallbackTransport)
	if gotFB == fb {
		t.Fatal("FallbackTransport not cloned")
	}
	if got := gotFB.Base.(*http.Transport).ResponseHeaderTimeout; got != 200*time.Millisecond {
		t.Errorf("FallbackTransport.Base RHT = %v, want 200ms", got)
	}
	if got := gotFB.Direct.(*http.Transport).ResponseHeaderTimeout; got != 200*time.Millisecond {
		t.Errorf("FallbackTransport.Direct RHT = %v, want 200ms", got)
	}

	strict := ForbidDirectReplay(&http.Client{Transport: leaf})
	gotStrict := WithResponseHeaderTimeout(strict.Transport, "minimax-code")
	if _, ok := gotStrict.(forbidDirectReplayTransport); !ok {
		t.Errorf("strict marker lost: got %T", gotStrict)
	}
	if !ForbidsDirectReplay(&http.Client{Transport: gotStrict}) {
		t.Error("cloned strict transport no longer forbids direct replay")
	}
	if got := gotStrict.(forbidDirectReplayTransport).base.(*http.Transport).ResponseHeaderTimeout; got != 200*time.Millisecond {
		t.Errorf("strict inner RHT = %v, want 200ms", got)
	}

	relay := RelayTransport("https://relay.example.com", leaf)
	gotRelay := WithResponseHeaderTimeout(relay, "minimax-code").(*relayTransport)
	if gotRelay == relay.(*relayTransport) {
		t.Fatal("relayTransport not cloned")
	}
	if gotRelay.relay.String() != "https://relay.example.com" {
		t.Errorf("relay target lost: %v", gotRelay.relay)
	}
	if got := gotRelay.base.(*http.Transport).ResponseHeaderTimeout; got != 200*time.Millisecond {
		t.Errorf("relay inner RHT = %v, want 200ms", got)
	}

	// The shared leaf is never mutated.
	if leaf.ResponseHeaderTimeout != 2*time.Minute {
		t.Errorf("shared leaf mutated: %v", leaf.ResponseHeaderTimeout)
	}
}

// TestWithResponseHeaderTimeoutPassthrough proves an unset env, a non-MiniMax
// provider or a nil transport returns the value unchanged: no clone, no
// mutation, so every other caller keeps the exact transport it had.
func TestWithResponseHeaderTimeoutPassthrough(t *testing.T) {
	leaf := &http.Transport{}
	if got := WithResponseHeaderTimeout(leaf, "minimax-code"); got != leaf {
		t.Error("unset env: transport changed")
	}
	t.Setenv(constants.MiniMaxCodeResponseHeaderTimeoutEnv, "200")
	if got := WithResponseHeaderTimeout(leaf, "deepseek"); got != leaf {
		t.Error("non-MiniMax provider: transport changed")
	}
	if got := WithResponseHeaderTimeout(nil, "minimax-code"); got != nil {
		t.Error("nil transport: got non-nil")
	}
}
