package constants

import (
	"crypto/tls"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

// TLSCurveEnv is the operator override for the offered TLS curves, a
// colon-separated list of group names. Matches upstream decolua/9router@bcab1426's
// NINEROUTER_TLS_ECDH_CURVE.
const TLSCurveEnv = "NINEROUTER_TLS_ECDH_CURVE"

// classicalCurveFallbacks is upstream bcab1426's default curve list
// (X25519:P-256:P-384). The PQ-hybrid groups Go 1.24+ prefers by default are
// excluded: some ISP DPI resets the ClientHello that leads with one, while the
// classical groups pass and P-256/P-384 cover servers without X25519.
var classicalCurveFallbacks = []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384}

// tlsCurveNames maps the group names NINEROUTER_TLS_ECDH_CURVE understands
// (OpenSSL spellings, upstream's own vocabulary) to Go curve IDs.
var tlsCurveNames = map[string]tls.CurveID{
	"X25519":         tls.X25519,
	"P-256":          tls.CurveP256,
	"P-384":          tls.CurveP384,
	"P-521":          tls.CurveP521,
	"X25519MLKEM768": tls.X25519MLKEM768,
}

// TLSCurvePreferences returns the curves the outbound transport offers:
// classicalCurveFallbacks, or the list NINEROUTER_TLS_ECDH_CURVE names when it
// holds at least one known group (a fresh slice per call, never shared).
func TLSCurvePreferences() []tls.CurveID {
	raw := os.Getenv(TLSCurveEnv)
	if strings.TrimSpace(raw) == "" {
		return slices.Clone(classicalCurveFallbacks)
	}
	var curves []tls.CurveID
	for _, name := range strings.Split(raw, ":") {
		if id, ok := tlsCurveNames[strings.TrimSpace(name)]; ok {
			curves = append(curves, id)
		}
	}
	if len(curves) == 0 {
		return slices.Clone(classicalCurveFallbacks)
	}
	return curves
}

// HTTPTransportConfig encapsulates connection pooling and timeout configurations
// for upstream HTTP transports in reverse proxying and streaming workloads.
type HTTPTransportConfig struct {
	// MaxIdleConns controls the maximum number of idle (keep-alive) connections across all hosts.
	MaxIdleConns int

	// MaxIdleConnsPerHost controls the maximum idle (keep-alive) connections to keep per-host.
	// Go standard library defaults this to 2, which causes connection thrashing under high concurrency.
	MaxIdleConnsPerHost int

	// IdleConnTimeout is the maximum amount of time an idle (keep-alive) connection will remain idle before closing itself.
	IdleConnTimeout time.Duration

	// TLSHandshakeTimeout specifies the maximum amount of time waiting to wait for a TLS handshake.
	TLSHandshakeTimeout time.Duration

	// ExpectContinueTimeout specifies the amount of time to wait for a server's first response headers
	// after fully writing the request headers if the request has an "Expect: 100-continue" header.
	ExpectContinueTimeout time.Duration

	// ResponseHeaderTimeout specifies the amount of time to wait for a server's response headers after fully writing the request.
	ResponseHeaderTimeout time.Duration

	// HTTP2PingIdleTimeout is how long an HTTP/2 connection may sit without
	// receiving a frame before the transport probes it with a PING. Zero
	// disables the probe, which is the historical behaviour: a connection an
	// intermediary dropped without FIN/RST stays in the pool, and every request
	// handed to it hangs until the client gives up.
	HTTP2PingIdleTimeout time.Duration

	// HTTP2PingTimeout is how long the transport waits for a PING
	// acknowledgement before closing the connection as dead.
	HTTP2PingTimeout time.Duration
}

// defaultKeepAliveTimeout caps how long an idle keep-alive socket may be held in
// the pool. Upstream/edge idle windows (Cloudflare, AWS Global Accelerator /
// NVIDIA NIM) drop idle sockets without a TCP RST; a pool that outlives that
// window hands the next request a poisoned socket. Matches upstream
// decolua/9router@963787f73 (DEFAULT_KEEPALIVE_TIMEOUT_MS).
const defaultKeepAliveTimeout = 4 * time.Second

// resolveKeepAliveTimeout reads FETCH_KEEPALIVE_TIMEOUT_MS (milliseconds) and
// caps the idle-connection TTL at that value; an unset, empty or invalid value
// falls back to defaultKeepAliveTimeout. Matches upstream's envMs override.
func resolveKeepAliveTimeout() time.Duration {
	if raw := os.Getenv("FETCH_KEEPALIVE_TIMEOUT_MS"); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return defaultKeepAliveTimeout
}

// ClaudeTLSPoolIdleTimeoutEnv names the operator override for the idle-connection
// TTL of the Claude Code wire transport pool (api.anthropic.com), in
// milliseconds. Upstream decolua/9router's wreq-js transport reads the same
// variable for the same pool; it is separate from FETCH_KEEPALIVE_TIMEOUT_MS
// because that one bounds the shared Go pool, whose idle sockets the edge reaps
// in seconds, while a wire-faithful session ticket on a 1.1 connection is worth
// holding for a whole idle window.
const ClaudeTLSPoolIdleTimeoutEnv = "CLAUDE_TLS_POOL_IDLE_TIMEOUT_MS"

// DefaultClaudeTLSPoolIdleTimeout is the idle TTL the Claude Code wire pool
// uses when the operator sets nothing (upstream default, 90s).
const DefaultClaudeTLSPoolIdleTimeout = 90 * time.Second

// ResolveClaudeTLSPoolIdleTimeout reads CLAUDE_TLS_POOL_IDLE_TIMEOUT_MS
// (milliseconds) and returns the Claude Code wire pool's idle-connection TTL; an
// unset, empty or non-numeric value keeps DefaultClaudeTLSPoolIdleTimeout.
func ResolveClaudeTLSPoolIdleTimeout() time.Duration {
	if raw := os.Getenv(ClaudeTLSPoolIdleTimeoutEnv); raw != "" {
		if ms, err := strconv.Atoi(raw); err == nil && ms > 0 {
			return time.Duration(ms) * time.Millisecond
		}
	}
	return DefaultClaudeTLSPoolIdleTimeout
}

// DefaultResponseHeaderTimeout is how long the chat transport waits for an
// upstream's response headers. A large prompt can spend minutes in prefill
// before the upstream sends the first byte, so this is a bound against a dead
// connection, not a generation budget. Overridable with
// FETCH_CONNECT_TIMEOUT_MS (upstream parity); see resolveResponseHeaderTimeout.
const DefaultResponseHeaderTimeout = 2 * time.Minute

// ResponseHeaderTimeoutEnv names the operator override for
// DefaultResponseHeaderTimeout, in milliseconds. Upstream decolua/9router reads
// the same variable for its fetch connect timeout.
const ResponseHeaderTimeoutEnv = "FETCH_CONNECT_TIMEOUT_MS"

// DefaultConnectTimeout bounds the total connect phase of one upstream
// attempt: the dial, a proxy CONNECT and the TLS handshake together. Each
// phase already carried its own bound (dial 30s, the stdlib's proxy CONNECT
// 60s, TLS handshake 10s) and nothing bounded the sum, so a request to a dead
// upstream burned ~100s of connect before the response-header wait even
// started, and the combo failover repeated the stack per account. The budget
// covers the connect phase only — once RoundTrip returns with response
// headers the deadline is cancelled, so a slow stream is never cut. A healthy
// connect is milliseconds, so the bound never sees a healthy path. Operator
// behaviour ported from 9router-pro v0.5.109-pro.19 (opt79); deliberately a
// constant rather than a new env surface.
const DefaultConnectTimeout = 45 * time.Second

// MinimaxCodeResponseHeaderTimeoutEnv names the operator override for the
// MiniMax Code regions' response-header wait, in milliseconds. Both regions
// (minimax-code, minimax-code-global) can hold response headers until
// generation finishes, which outlives the shared bound, so the operator
// raises the wait for those lanes instead of weakening it for every provider.
// Upstream decolua/9router@3ae3a417d6 reads the same variable for the same
// purpose; see ResolveMinimaxCodeResponseHeaderTimeout.
const MinimaxCodeResponseHeaderTimeoutEnv = "MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS"

// maxResponseHeaderTimeout keeps a typo from turning the dead-connection guard
// into an effectively unbounded wait.
const maxResponseHeaderTimeout = 30 * time.Minute

// DefaultHTTPTransportConfig defines the high-throughput production defaults for
// upstream LLM reverse-proxy connections.
var DefaultHTTPTransportConfig = HTTPTransportConfig{
	MaxIdleConns:          256,
	MaxIdleConnsPerHost:   128,
	IdleConnTimeout:       resolveKeepAliveTimeout(),
	TLSHandshakeTimeout:   10 * time.Second,
	ExpectContinueTimeout: 1 * time.Second,
	ResponseHeaderTimeout: DefaultResponseHeaderTimeout,
	HTTP2PingIdleTimeout:  resolveHTTP2PingIdleTimeout(),
	HTTP2PingTimeout:      resolveHTTP2PingTimeout(),
}

// envTimeoutMS reads a whole number of milliseconds from name and returns
// (value, true) when it holds a positive one. An unset, empty, non-numeric or
// non-positive value means "use the caller's own default", and a value above
// the ceiling is clamped rather than honoured.
func envTimeoutMS(name string) (time.Duration, bool) {
	raw := os.Getenv(name)
	if raw == "" {
		return 0, false
	}
	ms, err := strconv.Atoi(raw)
	if err != nil || ms <= 0 {
		return 0, false
	}
	// Clamp in milliseconds, before converting to nanoseconds. Converting
	// first lets a large value overflow time.Duration (int64 ns), and a
	// negative duration from that wrap can slip past the ceiling check and
	// reach the transport as a nonsensical timeout.
	maxMS := int(maxResponseHeaderTimeout / time.Millisecond)
	if ms > maxMS {
		return maxResponseHeaderTimeout, true
	}
	return time.Duration(ms) * time.Millisecond, true
}

// resolveResponseHeaderTimeout reads FETCH_CONNECT_TIMEOUT_MS (milliseconds)
// and returns (value, true) when it holds a positive whole number. An unset,
// empty, non-numeric or non-positive value means "use the config field", and a
// value above the ceiling is clamped rather than honoured.
func resolveResponseHeaderTimeout() (time.Duration, bool) {
	return envTimeoutMS(ResponseHeaderTimeoutEnv)
}

// ResolveMinimaxCodeResponseHeaderTimeout reads
// MINIMAX_CODE_RESPONSE_HEADERS_TIMEOUT_MS (milliseconds) and reports
// (value, true) when it holds a positive whole number, clamped to the shared
// 30-minute ceiling. An unset, empty, non-numeric or non-positive value falls
// back to the shared FETCH_CONNECT_TIMEOUT_MS behaviour, which itself reports
// false when it is equally unusable — the caller then keeps the timeout its
// client already carries.
func ResolveMinimaxCodeResponseHeaderTimeout() (time.Duration, bool) {
	if timeout, ok := envTimeoutMS(MinimaxCodeResponseHeaderTimeoutEnv); ok {
		return timeout, true
	}
	return resolveResponseHeaderTimeout()
}

// NVIDIAResponseHeaderTimeoutEnv names the operator override for the NVIDIA
// lane's response-header wait, in milliseconds.
const NVIDIAResponseHeaderTimeoutEnv = "NVIDIA_RESPONSE_HEADERS_TIMEOUT_MS"

// DefaultNVIDIAResponseHeaderTimeout is how long the NVIDIA lane waits for
// response headers. NIM screens request media BEFORE emitting response
// headers — for streaming and buffered requests alike — so the lane's
// time-to-first-header legitimately runs minutes and outlives the shared
// 2-minute bound: every vision request slower than that died as the router's
// own 502 ("http2: timeout awaiting response headers", issue #3019) while
// upstream decolua/9router — whose proxyFetch.js configures no headersTimeout
// — still waited on undici's 300s default. The lane default matches it.
const DefaultNVIDIAResponseHeaderTimeout = 5 * time.Minute

// ResolveNVIDIAResponseHeaderTimeout reports the NVIDIA lane's response-header
// wait. NVIDIA_RESPONSE_HEADERS_TIMEOUT_MS wins when it is a positive whole
// number, clamped to the shared 30-minute ceiling; an unset, empty, invalid or
// non-positive value keeps the undici-parity lane default. The shared
// FETCH_CONNECT_TIMEOUT_MS deliberately does not reach this lane — that shared
// bound is what starves it, so only the lane variable can move the wait.
func ResolveNVIDIAResponseHeaderTimeout() time.Duration {
	if timeout, ok := envTimeoutMS(NVIDIAResponseHeaderTimeoutEnv); ok {
		return timeout
	}
	return DefaultNVIDIAResponseHeaderTimeout
}

// defaultHTTP2PingTimeout is how long a PING probe waits for an
// acknowledgement before the connection is treated as dead. Matches upstream's
// RELAY_HTTP2_PING_TIMEOUT default of 15s.
const defaultHTTP2PingTimeout = 15 * time.Second

// resolveHTTP2PingIdleTimeout reads RELAY_HTTP2_PING_IDLE_TIMEOUT (seconds).
// Zero disables the probe, matching upstream: an operator who does not want the
// extra frames opts out rather than tuning the interval.
func resolveHTTP2PingIdleTimeout() time.Duration {
	return secondsEnvDuration("RELAY_HTTP2_PING_IDLE_TIMEOUT", 0)
}

// resolveHTTP2PingTimeout reads RELAY_HTTP2_PING_TIMEOUT (seconds), the wait
// for a PING acknowledgement once a probe is sent.
func resolveHTTP2PingTimeout() time.Duration {
	return secondsEnvDuration("RELAY_HTTP2_PING_TIMEOUT", int(defaultHTTP2PingTimeout/time.Second))
}

// secondsEnvDuration reads a duration in whole seconds from name, returning
// fallback when the variable is unset, empty, negative, or not an integer.
func secondsEnvDuration(name string, fallbackSeconds int) time.Duration {
	raw := os.Getenv(name)
	if raw == "" {
		return time.Duration(fallbackSeconds) * time.Second
	}
	seconds, err := strconv.Atoi(raw)
	if err != nil || seconds < 0 {
		return time.Duration(fallbackSeconds) * time.Second
	}
	return time.Duration(seconds) * time.Second
}

// Configure applies the connection pool and timeout settings to an existing *http.Transport.
func (c HTTPTransportConfig) Configure(t *http.Transport) {
	if t == nil {
		return
	}
	t.ForceAttemptHTTP2 = true
	t.MaxIdleConns = c.MaxIdleConns
	t.MaxIdleConnsPerHost = c.MaxIdleConnsPerHost
	t.IdleConnTimeout = c.IdleConnTimeout
	t.TLSHandshakeTimeout = c.TLSHandshakeTimeout
	t.ExpectContinueTimeout = c.ExpectContinueTimeout
	t.ResponseHeaderTimeout = c.ResponseHeaderTimeout
	// An HTTP/2 connection that an intermediary dropped without FIN/RST stays
	// in the idle pool, and the next request handed to it hangs until the client
	// gives up. The PING probe catches that at the idle boundary instead of at
	// the request boundary. Zero disables it, which is the historical behaviour.
	if c.HTTP2PingIdleTimeout > 0 {
		if t.HTTP2 == nil {
			t.HTTP2 = &http.HTTP2Config{}
		}
		t.HTTP2.SendPingTimeout = c.HTTP2PingIdleTimeout
		if c.HTTP2PingTimeout > 0 {
			t.HTTP2.PingTimeout = c.HTTP2PingTimeout
		}
	}
	// Upstream decolua/9router@bcab1426 parity: the outbound ClientHello offers
	// classical groups so ISP DPI that resets the PQ-hybrid list still gets a
	// handshake. MinVersion stays untouched — this is a fallback list, not a floor.
	if t.TLSClientConfig == nil {
		t.TLSClientConfig = &tls.Config{}
	}
	t.TLSClientConfig.CurvePreferences = TLSCurvePreferences()
}

// NewTransport instantiates a fresh *http.Transport with these settings applied and Proxy: nil.
func (c HTTPTransportConfig) NewTransport() *http.Transport {
	t := &http.Transport{
		Proxy: nil,
	}
	c.Configure(t)
	// Resolve the operator override here, at construction time, rather than in
	// the package var: .env is synced into the process environment by main()
	// after package init, so an init-time read would miss it. Only the default
	// is overridden; an explicit per-call ResponseHeaderTimeout still wins.
	if c.ResponseHeaderTimeout == DefaultResponseHeaderTimeout {
		if timeout, ok := resolveResponseHeaderTimeout(); ok {
			t.ResponseHeaderTimeout = timeout
		}
	}
	return t
}
