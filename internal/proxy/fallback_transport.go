package proxy

import (
	"bytes"
	"io"
	"net/http"
	"sync"

	"9router/proxy/internal/log"
)

var (
	defaultDirectTransportOnce sync.Once
	defaultDirectTransport     http.RoundTripper
)

func defaultDirect() http.RoundTripper {
	defaultDirectTransportOnce.Do(func() {
		defaultDirectTransport = NewDirectSafeTransport()
	})
	return defaultDirectTransport
}

type FallbackTransport struct {
	Base   http.RoundTripper
	Direct http.RoundTripper
}

func (t *FallbackTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	base := t.Base
	if base == nil {
		base = http.DefaultTransport
	}
	direct := t.Direct
	if direct == nil {
		direct = defaultDirect()
	}

	// Buffer body if present and not replayable
	var bodyBytes []byte
	if req.Body != nil && req.GetBody == nil {
		var err error
		bodyBytes, err = io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(bodyBytes))
		req.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(bodyBytes)), nil
		}
	}

	resp, err := base.RoundTrip(req)
	if isProxyFailure(err, resp) {
		// The strict gate below doRequestOnce cannot act on a replay that
		// never returns to it: fall through to Direct here and a strict
		// request answers from the host's real IP. Return the refusal.
		if strictOnly(req.Context()) {
			log.Warn("proxy", "proxy failed, strict forbids direct fallback", "url", req.URL.String(), "error", err)
			return resp, err
		}
		if noReplay(req.Context()) && !isUnsentFailure(err) {
			log.Warn("proxy", "proxy failed, no-replay forbids direct fallback", "url", req.URL.String(), "error", err)
			return resp, err
		}
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
		directReq := req.Clone(req.Context())
		if req.GetBody != nil {
			directReq.Body, _ = req.GetBody()
		}
		return direct.RoundTrip(directReq)
	}
	return resp, err
}

// NewFallbackTransport wraps a transport with automatic direct fallback on proxy refusal.
func NewFallbackTransport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &FallbackTransport{
		Base:   base,
		Direct: defaultDirect(),
	}
}
