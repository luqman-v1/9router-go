package proxy

import (
	"net/http"
	"time"

	"9router/proxy/internal/constants"
)

// MiniMaxCodeHeaderTimeout reports whether provider is a MiniMax Code region
// (minimax-code, minimax-code-global) with an active
// MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS override, and the bound. The chat
// handler's bounded client pool uses it to namespace its cache entry only when
// an override is active, so unrelated providers keep sharing the historical
// entry.
func MiniMaxCodeHeaderTimeout(provider string) (time.Duration, bool) {
	switch provider {
	case "minimax-code", "minimax-code-global":
		return constants.MiniMaxCodeResponseHeaderTimeout()
	default:
		return 0, false
	}
}

// WithResponseHeaderTimeout returns tr unchanged unless provider is a MiniMax
// Code region and the operator set a valid
// MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS. In that case it returns a deep copy
// of the transport tree with only ResponseHeaderTimeout bumped on every
// *http.Transport leaf, so the SSRF dialer, the proxy resolver, the keep-alive
// pool and any strict/relay marker travel untouched and the shared transport is
// never mutated. An unknown RoundTripper is returned unchanged: it cannot be
// retimed safely, so the caller keeps the exact transport it had.
func WithResponseHeaderTimeout(tr http.RoundTripper, provider string) http.RoundTripper {
	if tr == nil {
		return tr
	}
	timeout, ok := MiniMaxCodeHeaderTimeout(provider)
	if !ok {
		return tr
	}
	return cloneWithHeaderTimeout(tr, timeout)
}

// cloneWithHeaderTimeout deep-copies the transport tree, bumping
// ResponseHeaderTimeout on every *http.Transport leaf. The known wrappers are
// copied with their policy fields intact, so a strict pool keeps refusing the
// direct replay and a relay keeps its target while the bound reaches the inner
// transport.
func cloneWithHeaderTimeout(tr http.RoundTripper, timeout time.Duration) http.RoundTripper {
	switch t := tr.(type) {
	case *http.Transport:
		clone := t.Clone()
		clone.ResponseHeaderTimeout = timeout
		return clone
	case *FallbackTransport:
		clone := *t
		clone.Base = cloneWithHeaderTimeout(t.Base, timeout)
		clone.Direct = cloneWithHeaderTimeout(t.Direct, timeout)
		return &clone
	case forbidDirectReplayTransport:
		return forbidDirectReplayTransport{base: cloneWithHeaderTimeout(t.base, timeout)}
	case *relayTransport:
		clone := *t
		clone.base = cloneWithHeaderTimeout(t.base, timeout)
		return &clone
	default:
		return tr
	}
}
