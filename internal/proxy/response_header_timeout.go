package proxy

import (
	"net/http"
	"time"
)

// WithResponseHeaderTimeout returns a client that bounds the wait for upstream
// response headers at timeout, keeping every egress decision the base client
// carries: its proxy, its edge relay, its strict-proxy no-direct-replay marker
// and its SSRF-safe dialers. The shared transports are never mutated — Go
// offers no per-request ResponseHeaderTimeout, so the bound rides on clones
// that start with their own connection pool while other providers keep their
// pool and their bound. Callers memoize the result per base client so the lane
// reuses one pool instead of cloning per request.
//
// A client whose chain ends in no *http.Transport, or whose transports already
// wait exactly this long, is returned unchanged.
func WithResponseHeaderTimeout(client *http.Client, timeout time.Duration) *http.Client {
	if client == nil || timeout <= 0 {
		return client
	}
	transport, changed := transportWithResponseHeaderTimeout(client.Transport, timeout)
	if !changed {
		return client
	}
	derived := *client
	derived.Transport = transport
	return &derived
}

// transportWithResponseHeaderTimeout re-applies rt's egress wiring around a
// transport whose response-header wait is timeout, reporting whether anything
// along the chain needed a new bound. Every wrapper type this router installs
// is handled so the derived client behaves exactly like the base one on every
// path — including the wrappers' own markers, which downstream (DoRequest's
// strict-proxy gate, ProxyURLForTarget) reads off the client.
func transportWithResponseHeaderTimeout(rt http.RoundTripper, timeout time.Duration) (http.RoundTripper, bool) {
	switch t := rt.(type) {
	case *http.Transport:
		// Clone, never mutate: the base transport is shared with every other
		// provider dialing the same host, and a shorter or longer bound here
		// would apply to all of them.
		if t.ResponseHeaderTimeout == timeout {
			return t, false
		}
		clone := t.Clone()
		clone.ResponseHeaderTimeout = timeout
		return clone, true
	case *FallbackTransport:
		base, baseChanged := transportWithResponseHeaderTimeout(t.Base, timeout)
		direct, directChanged := transportWithResponseHeaderTimeout(t.Direct, timeout)
		if !baseChanged && !directChanged {
			return t, false
		}
		return &FallbackTransport{Base: base, Direct: direct}, true
	case connectBudgetTransport:
		base, baseChanged := transportWithResponseHeaderTimeout(t.base, timeout)
		if !baseChanged {
			return t, false
		}
		return connectBudgetTransport{base: base, timeout: t.timeout}, true
	case *relayTransport:
		// The relay only moves the dial; the header wait happens on the base
		// transport underneath it, so the relay is re-wrapped as-is.
		base, baseChanged := transportWithResponseHeaderTimeout(t.base, timeout)
		if !baseChanged {
			return t, false
		}
		return &relayTransport{base: base, relay: t.relay}, true
	case forbidDirectReplayTransport:
		base, baseChanged := transportWithResponseHeaderTimeout(t.base, timeout)
		if !baseChanged {
			return t, false
		}
		return forbidDirectReplayTransport{base: base}, true
	}
	return rt, false
}
