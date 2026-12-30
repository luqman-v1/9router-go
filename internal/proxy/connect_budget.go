package proxy

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"
	"time"
)

type connectBudgetTransport struct {
	base    http.RoundTripper
	timeout time.Duration
}

// WithConnectBudget wraps rt so each request's connect phase is bounded by
// timeout. A non-positive timeout returns rt unchanged.
func WithConnectBudget(rt http.RoundTripper, timeout time.Duration) http.RoundTripper {
	if timeout <= 0 {
		return rt
	}
	return connectBudgetTransport{base: rt, timeout: timeout}
}

func (t connectBudgetTransport) ConnectBudget() time.Duration { return t.timeout }

type connectBudgetError struct {
	timeout time.Duration
	err     error
}

func (e *connectBudgetError) Error() string {
	return fmt.Sprintf("connect budget %v exceeded: %v", e.timeout, e.err)
}

func (e *connectBudgetError) Unwrap() error { return e.err }

func (e *connectBudgetError) Timeout() bool { return true }

func (e *connectBudgetError) Temporary() bool { return true }

var _ net.Error = (*connectBudgetError)(nil)

func (t connectBudgetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.timeout <= 0 {
		return t.base.RoundTrip(req)
	}
	ctx, cancel := context.WithCancel(req.Context())
	var exceeded atomic.Bool
	timer := time.AfterFunc(t.timeout, func() {
		exceeded.Store(true)
		cancel()
	})
	// Stop the connect budget once the TCP/proxy/TLS handshake yields a
	// connection; waiting for upstream response headers is governed by
	// Transport.ResponseHeaderTimeout.
	trace := &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) {
			timer.Stop()
		},
	}
	ctx = httptrace.WithClientTrace(ctx, trace)
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	timer.Stop()
	switch {
	case err == nil:
		// Headers are in hand. The child context is left un-cancelled on
		// purpose: cancelling it here would close the response body
		// mid-stream, and it is released with the request context that
		// owns it.
		return resp, nil
	case exceeded.Load():
		return nil, &connectBudgetError{timeout: t.timeout, err: context.DeadlineExceeded}
	default:
		cancel()
		return nil, err
	}
}
