package executor

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"9router/proxy/internal/providers"
	"9router/proxy/internal/proxy"
)

// A 403 or a non-overload 429 means upstream spent or flagged the session the
// request traveled on (#5559). The rotating forward must drop that id so the
// next request mints a fresh one instead of reusing it until restart.
func TestForwardOpenCodeRotatingDropsSpentSession(t *testing.T) {
	cases := []struct {
		name string
		ue   *proxy.UpstreamError
	}{
		{"quota 429", usageLimitErr()},
		{"403", &proxy.UpstreamError{StatusCode: http.StatusForbidden, Body: []byte(`{"error":{"type":"FreeTierError","message":"free tier"}}`)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dropped := 0
			_, err := forwardOpenCodeRotating(context.Background(),
				func() (*http.Response, error) { return nil, tc.ue },
				func() (*http.Response, error) { return nil, context.Canceled },
				nil,
				func() { dropped++ })
			if err == nil {
				t.Fatal("the failure must be reported when no rotation is available")
			}
			if dropped != 1 {
				t.Errorf("expected the spent session to be dropped once, got %d", dropped)
			}
		})
	}
}

// An overload 429 is load shedding, not a verdict on the session: the id must
// survive so the retry can reuse it.
func TestForwardOpenCodeRotatingKeepsSessionOnOverload(t *testing.T) {
	origBase, origMax := openCodeOverloadBaseDelay, openCodeOverloadMaxDelay
	openCodeOverloadBaseDelay, openCodeOverloadMaxDelay = time.Millisecond, time.Millisecond
	t.Cleanup(func() { openCodeOverloadBaseDelay, openCodeOverloadMaxDelay = origBase, origMax })

	dropped := 0
	_, _ = forwardOpenCodeRotating(context.Background(),
		func() (*http.Response, error) { return nil, overloadErr() },
		func() (*http.Response, error) { return nil, context.Canceled },
		nil,
		func() { dropped++ })
	if dropped != 0 {
		t.Errorf("an overload 429 must not drop the session, got %d", dropped)
	}
}

// The forget hook is built for every router-owned stable session: hint-less
// requests and translated non-native client ids. A native `ses_` session and a
// keyed lane are never dropped.
func TestForgetOpencodeStableSession(t *testing.T) {
	native := "ses_000000000fcfabcdefghijklmn"
	if forgetOpencodeStableSession(&Request{ConnectionID: "conn-1", SessionID: native}, true, native) != nil {
		t.Error("a native client session must yield no drop hook")
	}
	if forgetOpencodeStableSession(&Request{ConnectionID: "conn-1"}, false, "ses_x") != nil {
		t.Error("a keyed lane must yield no drop hook")
	}

	drop := forgetOpencodeStableSession(&Request{ConnectionID: "conn-drop"}, true, "ses_drop")
	if drop == nil {
		t.Fatal("expected a drop hook for a stable-session request")
	}
	drop()

	uuid := "01a21c78-3cb9-771c-be11-1e5b4a46b8a1"
	clientDrop := forgetOpencodeStableSession(&Request{ConnectionID: "conn-1", SessionID: uuid}, true, "ses_client")
	if clientDrop == nil {
		t.Fatal("expected a drop hook for a non-native client session")
	}
	clientDrop()
}

func TestOpencodeSessionHint_NonNativeClientSessionStableAndRotatable(t *testing.T) {
	req := &Request{ConnectionID: "conn-client-hint", SessionID: "01a21c78-3cb9-771c-be11-1e5b4a46b8a1"}
	first := opencodeSessionHint(req, true)
	if !proxy.IsCanonicalOpenCodeSession(first) {
		t.Fatalf("translated session %q is not canonical", first)
	}
	key := opencodeStableSessionKey(req, true)
	if key == "" {
		t.Fatal("a non-native client session must get a router-owned key")
	}
	if second := opencodeSessionHint(req, true); second != first {
		t.Fatalf("client session hint changed across turns: %q -> %q", first, second)
	}
	if !proxy.StableOpenCodeSessionEstablished(key, first) {
		t.Fatal("setup: the session must have prior turns for this lifecycle assertion")
	}
	rotated := 0
	rotate := opencodeSessionRotation(req, true, first, func(session string) {
		rotated++
		if session == first {
			t.Errorf("rotation installed the same spent session: %q", session)
		}
	})
	if rotate == nil {
		t.Fatal("a non-native client session must get a rotation hook")
	}
	rotate()
	if rotated != 1 {
		t.Fatalf("expected one rotation, got %d", rotated)
	}
	if fresh := proxy.StableOpenCodeSessionID(key); fresh == first {
		t.Error("rotation must replace the spent session in the cache")
	}
}

// A router-minted session on its very first use (uses == 1) must still carry a
// rotation hook. Before the 2026-11-30 fix, a 429 FreeUsageLimitError on a
// freshly opened omp conversation was reported with no replay at all: the
// hook was gated on StableOpenCodeSessionEstablished, which only flips on the
// second use. This test fails on that gate and passes with the hook present.
func TestOpencodeSessionRotation_FreshSessionIsRotatable(t *testing.T) {
	req := &Request{ConnectionID: "conn-fresh-rotation"}
	first := opencodeSessionHint(req, true)
	key := opencodeStableSessionKey(req, true)
	if proxy.StableOpenCodeSessionEstablished(key, first) {
		t.Fatal("setup: this session must be fresh (single use)")
	}
	rotated := 0
	rotate := opencodeSessionRotation(req, true, first, func(session string) {
		rotated++
		if session == first {
			t.Errorf("fresh-session rotation installed the same spent session %q", session)
		}
	})
	if rotate == nil {
		t.Fatal("a fresh router-owned session must still have a rotation hook")
	}
	rotate()
	if rotated != 1 {
		t.Fatalf("expected one fresh-session rotation, got %d", rotated)
	}
}

// The replay is bounded to one extra round-trip. When a brand-new session is
// refused twice (first verdict plus the fresh-session replay), the second
// verdict is surfaced rather than replayed again — otherwise a spent egress
// would keep the gateway busy forever. This test fails if a third attempt is
// made and passes with the single rotation.
func TestForwardOpenCodeRotating_FreshSessionStopsAfterOneReplay(t *testing.T) {
	attempts := 0
	rotations := 0
	_, err := forwardOpenCodeRotating(context.Background(),
		func() (*http.Response, error) { attempts++; return nil, usageLimitErr() },
		func() (*http.Response, error) { return nil, context.Canceled },
		func() { rotations++ }, nil)
	var ue *proxy.UpstreamError
	if !errors.As(err, &ue) || ue.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected the second quota verdict to surface, got %v", err)
	}
	if attempts != 2 || rotations != 1 {
		t.Errorf("expected exactly one replay and one rotation, got attempts=%d rotations=%d", attempts, rotations)
	}
}

// The gate accounts free quota per x-opencode-project as well as per session:
// when the installation project bucket is spent, a fresh session alone is
// refused again (measured live 2026-12-24: a fresh DATA_DIR — a fresh project
// id — answered 200 on the same egress and request shape that the spent
// installation project answered 429 for every free model). Rotation must
// therefore move the session AND the project, and the new project must stick
// to the fresh session for later requests instead of reverting to the spent
// installation project on the next turn.
func TestRotateOpencodeStableSessionRotatesProject(t *testing.T) {
	const key = "rotate-project-test"
	baseProject := proxy.OpenCodeProjectID()
	first := proxy.StableOpenCodeSessionID(key)
	if got := proxy.BuildOpenCodeHeaders(nil, first, true)["x-opencode-project"]; got != baseProject {
		t.Fatalf("setup: fresh stable session must start on the installation project, got %q want %q", got, baseProject)
	}

	var installed string
	rotate := rotateOpencodeStableSession(key, first, func(session string) { installed = session })
	if rotate == nil {
		t.Fatal("expected a rotation hook for a stable-session request")
	}
	rotate()

	rotated := proxy.BuildOpenCodeHeaders(nil, installed, true)["x-opencode-project"]
	if rotated == "" || rotated == baseProject {
		t.Errorf("rotation must move the request off the spent installation project %q, got %q", baseProject, rotated)
	}
	if again := proxy.BuildOpenCodeHeaders(nil, installed, true)["x-opencode-project"]; again != rotated {
		t.Errorf("the rotated project must stick to the fresh session: first %q, later %q", rotated, again)
	}

	// A racing second rotation with the stale id reinstalls the current
	// session; it must keep the project that session already rotated to.
	rotate2 := rotateOpencodeStableSession(key, first, func(session string) { installed = session })
	rotate2()
	if got := proxy.BuildOpenCodeHeaders(nil, installed, true)["x-opencode-project"]; got != rotated {
		t.Errorf("a lost rotation race must keep the rotated project %q, got %q", rotated, got)
	}
}

// zenHeaders rebuilds headers on rotation from the config copy whose
// StaticHeaders still hold the previous build (including the spent project).
// The stale copy must not resurrect the old project over the rotated one.
func TestZenHeadersRotatedProjectSurvivesStaleStaticHeaders(t *testing.T) {
	const key = "rotate-project-zen-test"
	first := proxy.StableOpenCodeSessionID(key)
	stale := proxy.OpenCodeProjectID()
	cfg := &providers.ProviderConfig{StaticHeaders: proxy.BuildOpenCodeHeaders(nil, first, true)}

	var installed string
	rotate := rotateOpencodeStableSession(key, first, func(session string) { installed = session })
	if rotate == nil {
		t.Fatal("expected a rotation hook for a stable-session request")
	}
	rotate()

	want := proxy.BuildOpenCodeHeaders(nil, installed, true)["x-opencode-project"]
	got := zenHeaders(cfg, installed, true, true)["x-opencode-project"]
	if got == stale {
		t.Errorf("zenHeaders resurrected the spent installation project %q over the rotated one", stale)
	}
	if got != want {
		t.Errorf("zenHeaders project = %q, want the rotated project %q", got, want)
	}
}
