package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"9router/proxy/internal/constants"
)

// delayedHeaderServer holds the response headers for delay, so the response
// headers arrive later than the client's response-header wait. record, when
// set, receives the x-relay-target header of every request, synchronized
// because a timed-out request's handler goroutine outlives the client call.
func delayedHeaderServer(t *testing.T, delay time.Duration, record func(string)) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if record != nil {
			record(r.Header.Get("x-relay-target"))
		}
		time.Sleep(delay)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// The shared transports must never be mutated: the derived client's bound is
// its own, and every other provider keeps the bound and the pool it had.
func TestWithResponseHeaderTimeoutLeavesSharedTransportUntouched(t *testing.T) {
	base := constants.DefaultHTTPTransportConfig.NewTransport()
	client := &http.Client{Transport: base, Timeout: 0}
	want := base.ResponseHeaderTimeout

	derived := WithResponseHeaderTimeout(client, 90*time.Second)
	if derived == client {
		t.Fatal("the derived client is the base client, so the bound was not applied")
	}
	derivedTransport, ok := derived.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("derived transport is %T, want *http.Transport", derived.Transport)
	}
	if derivedTransport.ResponseHeaderTimeout != 90*time.Second {
		t.Errorf("derived ResponseHeaderTimeout = %v, want 1m30s", derivedTransport.ResponseHeaderTimeout)
	}
	if base.ResponseHeaderTimeout != want {
		t.Errorf("the shared transport was mutated: ResponseHeaderTimeout = %v, want %v", base.ResponseHeaderTimeout, want)
	}
	if derived.Transport == client.Transport {
		t.Error("the derived client reuses the shared transport")
	}
}

// A transport that already waits exactly this long needs no clone: the base
// client, with its pool, is the right answer.
func TestWithResponseHeaderTimeoutNoOpWhenAlreadyMatching(t *testing.T) {
	base := constants.DefaultHTTPTransportConfig.NewTransport()
	client := &http.Client{Transport: base}
	if got := WithResponseHeaderTimeout(client, base.ResponseHeaderTimeout); got != client {
		t.Errorf("an already-matching timeout cloned the client, splitting the connection pool")
	}
}

// Every egress decision the base client carries must survive the derivation:
// the assigned proxy, the edge relay's stamped destination, and the
// strict-proxy no-direct-replay marker DoRequest reads off the client.
func TestWithResponseHeaderTimeoutPreservesEgressWiring(t *testing.T) {
	proxyTransport := NewSafeTransportForProxy("http://proxy.invalid:3128")
	proxyClient := ForbidDirectReplay(&http.Client{Transport: proxyTransport})

	t.Run("assigned proxy and strict marker survive", func(t *testing.T) {
		if !ForbidsDirectReplay(proxyClient) {
			t.Fatal("the base client should carry the strict-proxy marker")
		}
		derived := WithResponseHeaderTimeout(proxyClient, 5*time.Minute)
		if !ForbidsDirectReplay(derived) {
			t.Error("the strict-proxy no-direct-replay marker was lost")
		}
		if got, want := ProxyURLForTarget(derived, &url.URL{Scheme: "https", Host: "api.minimax.io"}), "http://proxy.invalid:3128"; got != want {
			t.Errorf("derived proxy = %q, want %q", got, want)
		}
		if got := WithResponseHeaderTimeout(derived, 4*time.Minute); got.Transport == proxyClient.Transport {
			t.Error("a second timeout re-wrapped the shared proxy transport instead of cloning it")
		}
	})

	t.Run("relay still routes to the relay", func(t *testing.T) {
		relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if got := r.Header.Get("x-relay-target"); got != "" {
				w.Header().Set("X-Seen-Target", got)
			}
			_, _ = io.WriteString(w, `{"ok":true}`)
		}))
		defer relay.Close()

		client := &http.Client{Transport: RelayTransport(relay.URL, constants.DefaultHTTPTransportConfig.NewTransport())}
		derived := WithResponseHeaderTimeout(client, 5*time.Minute)
		resp, err := derived.Get("https://api.minimax.io/v1/messages")
		if err != nil {
			t.Fatalf("GET through the derived relay client: %v", err)
		}
		defer resp.Body.Close()
		if got := resp.Header.Get("X-Seen-Target"); got != "https://api.minimax.io" {
			t.Errorf("the derived relay stamped x-relay-target = %q, want the request's own URL", got)
		}
	})
}

// A transport outside this router's wrappers is left alone rather than being
// rebuilt into something that loses its behaviour.
func TestWithResponseHeaderTimeoutUnknownTransportUnchanged(t *testing.T) {
	client := &http.Client{Transport: roundTripperFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
	})}
	if got := WithResponseHeaderTimeout(client, time.Minute); got != client {
		t.Error("an unknown transport was rewritten")
	}
	if got := WithResponseHeaderTimeout(nil, time.Minute); got != nil {
		t.Error("a nil client was rewritten")
	}
	if got := WithResponseHeaderTimeout(client, 0); got != client {
		t.Error("a non-positive timeout was applied")
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// The end-to-end behaviour the override exists for: an upstream that holds the
// response headers longer than the shared wait is served by a lane with a
// longer one, and an upstream slower than the lane's own wait still fails.
func TestWithResponseHeaderTimeoutDelayedHeaders(t *testing.T) {
	t.Run("plain transport", func(t *testing.T) {
		srv := delayedHeaderServer(t, 400*time.Millisecond, nil)
		client := &http.Client{Transport: constants.DefaultHTTPTransportConfig.NewTransport()}

		fast := WithResponseHeaderTimeout(client, 50*time.Millisecond)
		if _, err := fast.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
			t.Errorf("GET with a 50ms wait = %v, want a response-header timeout", err)
		}

		slow := WithResponseHeaderTimeout(client, 30*time.Second)
		resp, err := slow.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET with a 30s wait: %v", err)
		}
		_ = resp.Body.Close()
	})

	// The chat handler's own client shape: a fallback transport wrapping the
	// safe and direct legs. Both legs must carry the bound, or a proxy refusal
	// replayed direct would silently wait the old duration.
	t.Run("fallback transport chain", func(t *testing.T) {
		srv := delayedHeaderServer(t, 400*time.Millisecond, nil)
		client := &http.Client{Transport: NewFallbackTransport(constants.DefaultHTTPTransportConfig.NewTransport())}

		fast := WithResponseHeaderTimeout(client, 50*time.Millisecond)
		if _, err := fast.Get(srv.URL); err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
			t.Errorf("GET with a 50ms wait = %v, want a response-header timeout", err)
		}

		slow := WithResponseHeaderTimeout(client, 30*time.Second)
		resp, err := slow.Get(srv.URL)
		if err != nil {
			t.Fatalf("GET with a 30s wait: %v", err)
		}
		_ = resp.Body.Close()
	})

	// The relay path: the wait happens on the transport under the relay, and
	// the request must still arrive at the relay with its destination.
	t.Run("relay transport chain", func(t *testing.T) {
		var (
			seenMu sync.Mutex
			seen   string
		)
		srv := delayedHeaderServer(t, 400*time.Millisecond, func(target string) {
			seenMu.Lock()
			seen = target
			seenMu.Unlock()
		})
		client := &http.Client{Transport: RelayTransport(srv.URL, constants.DefaultHTTPTransportConfig.NewTransport())}

		fast := WithResponseHeaderTimeout(client, 50*time.Millisecond)
		if _, err := fast.Get("https://api.minimax.io/v1/messages"); err == nil || !strings.Contains(err.Error(), "timeout awaiting response headers") {
			t.Errorf("GET with a 50ms wait = %v, want a response-header timeout", err)
		}
		seenMu.Lock()
		relayTarget := seen
		seenMu.Unlock()
		if relayTarget != "https://api.minimax.io" {
			t.Errorf("x-relay-target = %q, want the request's own URL", relayTarget)
		}

		slow := WithResponseHeaderTimeout(client, 30*time.Second)
		resp, err := slow.Get("https://api.minimax.io/v1/messages")
		if err != nil {
			t.Fatalf("GET with a 30s wait: %v", err)
		}
		_ = resp.Body.Close()
	})
}
