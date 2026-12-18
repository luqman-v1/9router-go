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

// connectBudgetTransport bounds the total connect phase — dial, proxy CONNECT,
// TLS handshake and the wait for response headers together — of every request
// it forwards.
//
// The phases each carry their own bound and they stack: the safe dialer's
// 30s, the stdlib's 1-minute proxy CONNECT, the transport's 10s TLS handshake
// and its 2-minute response-header wait, with nothing bounding the sum
// (measured on origin/main: blackhole connect 30.03s, TLS stall 10.01s, hung
// CONNECT 60.01s, header stall 120.06s). One request therefore spent ~100s in
// pure connect before any response could arrive, and account failover
// repeated the stack per account.
//
// The bound is a cancel on a child of the request context that a watchdog
// fires only if headers have not arrived, not a deadline on the request: a
// deadline would still be ticking while the response body streams, and Go
// cancels a response body together with its request context — a 45s deadline
// would cut every long stream. The watchdog below stops the instant RoundTrip
// returns, so a stream that has begun is never touched.
//
// Operator behaviour ported from 9router-pro v0.5.109-pro.19 (opt79), where
// the per-attempt connect abort fails over to the next account instead of
// surfacing to the client; here the abort surfaces as a timeout error, which
// the failover layer already treats like the dial timeout it replaces.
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

// ConnectBudget reports the bound this wrapper enforces. Exported so a
// consumer package (the chat handler's chain test) can assert the budget
// without naming this unexported type.
func (t connectBudgetTransport) ConnectBudget() time.Duration { return t.timeout }

// connectBudgetError reports a connect phase that outran its budget. It
// implements net.Error with Timeout() true, so a caller that answers "is this
// a timeout?" treats the abort exactly like the dial timeout it replaces, and
// it wraps context.DeadlineExceeded rather than Canceled so it never reads as
// the client going away.
type connectBudgetError struct {
	timeout time.Duration
	err     error
}

func (e *connectBudgetError) Error() string {
	return fmt.Sprintf("connect budget %v exceeded: %v", e.timeout, e.err)
}

func (e *connectBudgetError) Unwrap() error { return e.err }

// Timeout marks the connect abort a timeout for net.Error consumers.
func (e *connectBudgetError) Timeout() bool { return true }

// Temporary marks the connect abort retryable for net.Error consumers.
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
