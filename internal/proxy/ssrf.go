package proxy

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"9router/proxy/internal/constants"
	"9router/proxy/internal/netguard"

	"golang.org/x/sync/singleflight"
)

var (
	// ErrSSRFBlocked is returned when an outbound dial attempts to reach a private,
	// loopback, link-local, or cloud metadata IP address without authorization.
	ErrSSRFBlocked = errors.New("request to private/reserved IP blocked by SSRF protection")
)

type allowLoopbackKey struct{}

type allowPrivateNetworkingKey struct{}

// WithAllowLoopback returns a child context that permits connections to loopback
// addresses (127.0.0.1, ::1, localhost). Used for local-by-design providers
// like ollama-local.
func WithAllowLoopback(ctx context.Context) context.Context {
	return context.WithValue(ctx, allowLoopbackKey{}, true)
}

// IsLoopbackAllowed reports whether loopback connections are permitted in the context.
func IsLoopbackAllowed(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(allowLoopbackKey{}).(bool)
	return v
}

// WithAllowPrivateNetworking returns a child context that permits connections
// to private/reserved addresses for that request only. It is the per-connection
// opt-in for a connection pointed at a local gateway, behind a Tailscale
// overlay, or on a LAN peer: the flag rides on the request context, so both
// the plain forwarder and every executor apply it at dial time. It leaves the
// process-wide ALLOW_PRIVATE_NETWORKING default untouched for anything that
// is not a connection.
func WithAllowPrivateNetworking(ctx context.Context) context.Context {
	return context.WithValue(ctx, allowPrivateNetworkingKey{}, true)
}

// IsPrivateNetworkingAllowedFor reports whether the request carries the
// per-connection private-networking opt-in.
func IsPrivateNetworkingAllowedFor(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(allowPrivateNetworkingKey{}).(bool)
	return v
}

// IsPrivateIP reports whether an IP address is private, loopback, link-local,
// cloud metadata, carrier-grade-NAT, or reserved.
//
// The predicate lives in internal/netguard so that every layer which has to
// answer this question can answer it the same way without an import cycle —
// internal/proxy already imports internal/translator. The copy that lived here
// checked only net.IP's stdlib predicates and so missed 100.64.0.0/10, which
// puts Alibaba Cloud's metadata endpoint (100.100.100.200) inside a range the
// guard called public.
//
// A caller that legitimately targets a private address — an ollama on loopback,
// a provider behind a Tailscale overlay — is served by WithAllowLoopback and
// ALLOW_PRIVATE_NETWORKING, which short-circuit the guard rather than needing
// it to be lenient.
func IsPrivateIP(ip net.IP) bool {
	return netguard.IsPrivateOrReserved(ip)
}

// IsPrivateNetworkingAllowed reports whether connections to private/local IPs
// are globally permitted via ALLOW_PRIVATE_NETWORKING.
//
// It defaults to TRUE: a gateway is normally run by an operator who controls
// its upstreams, and self-hosted/LAN providers (ollama on loopback, a second
// gateway on the LAN, a Tailscale peer) are a normal deployment rather than an
// anomaly. Set ALLOW_PRIVATE_NETWORKING=false to restore the strict default,
// which refuses private/reserved targets unless a request carries the
// per-connection opt-in (WithAllowPrivateNetworking).
func IsPrivateNetworkingAllowed() bool {
	v, ok := os.LookupEnv("ALLOW_PRIVATE_NETWORKING")
	if !ok {
		return true
	}
	b, err := strconv.ParseBool(strings.TrimSpace(v))
	if err != nil {
		// An unparseable value is a configuration error; fail closed rather
		// than silently re-enabling private dials.
		return false
	}
	return b
}

// NewSafeDialer returns a *net.Dialer equipped with an active socket ControlContext
// hook that aborts connection attempts to private or reserved IP addresses after
// DNS resolution (mitigating DNS rebinding).
func NewSafeDialer() *net.Dialer {
	return newSafeDialerForProxy(ambientProxyAllowlist())
}

// proxyAllowlist holds the outbound-proxy endpoints a transport is allowed to
// dial even though they resolve to a private address.
//
// The socket-level guard exists to stop a *request* from reaching an internal
// address. A request routed through an outbound proxy never dials the target at
// all — the proxy does — so applying the guard to the proxy's own address
// protects nothing and breaks the operator's egress path instead. That is the
// reported failure: an operator running the proxy on loopback (a local CONNECT
// proxy for DNS, a sandbox sidecar, the common Termux setup) had every upstream
// call answered with
//
//	proxyconnect tcp: dial tcp 127.0.0.1:8888: request to private/reserved IP
//	blocked by SSRF protection ... (strictProxy=true)
//
// The set is bounded because a connection pool can rotate endpoints; past the
// bound the first entries stay (they are the ones a pool reuses).
type proxyAllowlist struct {
	mu    sync.RWMutex
	hosts map[string]struct{}
}

const proxyAllowlistMax = 64

func newProxyAllowlist(hosts ...string) *proxyAllowlist {
	a := &proxyAllowlist{}
	for _, h := range hosts {
		a.allow(h)
	}
	return a
}

func (a *proxyAllowlist) allow(hostPort string) {
	if a == nil || hostPort == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hosts == nil {
		a.hosts = make(map[string]struct{}, 4)
	}
	if _, ok := a.hosts[hostPort]; ok {
		return
	}
	if len(a.hosts) >= proxyAllowlistMax {
		return
	}
	a.hosts[hostPort] = struct{}{}
}

func (a *proxyAllowlist) allows(ctx context.Context, address, host string) bool {
	if a == nil {
		return false
	}
	a.mu.RLock()
	_, exact := a.hosts[address]
	_, bare := a.hosts[host]
	empty := len(a.hosts) == 0
	a.mu.RUnlock()
	if exact || bare {
		return true
	}
	if empty {
		return false
	}
	// The dial address is an IP the guard is about to refuse. Exempt it only
	// when it is one of the configured proxies' resolved addresses.
	return a.matchesResolved(ctx, address, host)
}

func (a *proxyAllowlist) matchesResolved(ctx context.Context, address, host string) bool {
	ip := netguard.ParseIP(host)
	if ip == nil {
		return false
	}
	_, port, splitErr := net.SplitHostPort(address)
	if splitErr != nil {
		port = ""
	}
	a.mu.RLock()
	names := make([]string, 0, len(a.hosts))
	for h := range a.hosts {
		if netguard.ParseIP(h) == nil {
			// A bare remembered host can own any port; a host:port entry is
			// compared on its own port. The DNS answer is for the bare
			// hostname — a resolver has no notion of ports.
			name, p, err := net.SplitHostPort(h)
			if err != nil {
				name = h
				p = ""
			}
			if p == "" || p == port {
				names = append(names, name)
			}
		}
	}
	a.mu.RUnlock()
	for _, name := range names {
		for _, resolved := range resolveProxyIPs(ctx, name) {
			if resolved.Equal(ip) {
				return true
			}
		}
	}
	return false
}

const proxyResolutionTTL = 5 * time.Minute

type proxyResolution struct {
	ips     []net.IP
	expires time.Time
}

var (
	resolverMu       sync.RWMutex
	resolverCache    = map[string]proxyResolution{}
	resolverFailures = map[string]proxyFailure{}
	resolverInFlight singleflight.Group

	// lookupIPAddr is net.DefaultResolver.LookupIPAddr bound to the default
	// resolver, indirect so a test can supply answers without touching the
	// process resolver (the same seam pattern as proxyFromEnvironment above).
	lookupIPAddr = func(ctx context.Context, name string) ([]net.IPAddr, error) {
		return net.DefaultResolver.LookupIPAddr(ctx, name)
	}
)

type proxyFailure struct {
	expires time.Time
}

const proxyResolutionFailureTTL = 30 * time.Second

func resolveProxyIPs(ctx context.Context, name string) []net.IP {
	resolverMu.RLock()
	hit, ok := resolverCache[name]
	failed, failing := resolverFailures[name]
	resolverMu.RUnlock()
	now := time.Now()
	if ok && now.Before(hit.expires) {
		return hit.ips
	}
	if failing && now.Before(failed.expires) {
		return nil
	}
	v, _, _ := resolverInFlight.Do(name, func() (any, error) {
		addrs, err := lookupIPAddr(context.WithoutCancel(ctx), name)
		now := time.Now()
		if err != nil {
			resolverMu.Lock()
			resolverFailures[name] = proxyFailure{expires: now.Add(proxyResolutionFailureTTL)}
			resolverMu.Unlock()
			return nil, err
		}
		ips := make([]net.IP, 0, len(addrs))
		for _, addr := range addrs {
			ips = append(ips, addr.IP)
		}
		resolverMu.Lock()
		resolverCache[name] = proxyResolution{ips: ips, expires: now.Add(proxyResolutionTTL)}
		delete(resolverFailures, name)
		resolverMu.Unlock()
		return ips, nil
	})
	ips, _ := v.([]net.IP)
	return ips
}

var proxyFromEnvironment = http.ProxyFromEnvironment

func ambientProxyURL() *url.URL {
	req := &http.Request{URL: &url.URL{Scheme: "https", Host: "proxy-target.invalid"}}
	u, err := proxyFromEnvironment(req)
	if err != nil || u == nil || u.Host == "" {
		return nil
	}
	return u
}

func ambientProxyAllowlist() *proxyAllowlist {
	if u := ambientProxyURL(); u != nil {
		return newProxyAllowlist(u.Host)
	}
	return nil
}

func newSafeDialerForProxy(allow *proxyAllowlist) *net.Dialer {
	return newSafeDialer(allow, false)
}

func newStrictSafeDialer(allow *proxyAllowlist) *net.Dialer {
	return newSafeDialer(allow, true)
}

func newSafeDialer(allow *proxyAllowlist, strict bool) *net.Dialer {
	return &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		ControlContext: func(ctx context.Context, network, address string, c syscall.RawConn) error {
			if !strict && IsPrivateNetworkingAllowed() {
				return nil
			}
			if !strict && IsPrivateNetworkingAllowedFor(ctx) {
				return nil
			}
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				host = address
			}
			// The operator's own egress proxy is not the SSRF surface: the
			// request never reaches an internal target through it that the
			// request-scoped checks above have not already judged. The match
			// is against the address actually dialled — the resolved proxy IP
			// for a hostname-named proxy — so it exempts the proxy, not a
			// private *target* that happens to share its range (#1078).
			if allow.allows(ctx, address, host) {
				return nil
			}
			// netguard.ParseIP strips an IPv6 zone. net.ParseIP answers nil
			// for "::1%lo", and the nil branch below is "not an address, let
			// it through" — so a zoned literal dialled a loopback or metadata
			// target this hook exists to refuse.
			ip := netguard.ParseIP(host)
			if ip != nil {
				if ip.IsLoopback() && IsLoopbackAllowed(ctx) {
					return nil
				}
				if IsPrivateIP(ip) {
					return ErrSSRFBlocked
				}
			}
			return nil
		},
	}
}

// NewSafeTransport returns an *http.Transport configured with production pool
// defaults and an active SSRF-filtering DialContext. t.Proxy is
// http.ProxyFromEnvironment so the operator's ambient egress (HTTP_PROXY /
// HTTPS_PROXY / ALL_PROXY, including the values syncEnvFromViper lifts from
// .env) applies, and the dialer permits whatever endpoint that environment
// names. The stdlib does NOT consult the environment on its own: a *http.Transport
// with Proxy nil dials direct, so leaving the field nil silently ignored the
// operator's proxy (verified 2026-11-13: gateway with ALL_PROXY in .env egressed
// direct on poolless connections).
func NewSafeTransport() *http.Transport {
	t := NewSafeTransportForProxy("")
	t.Proxy = proxyFromEnvironment
	return t
}

// NewStrictSafeTransport is NewSafeTransport with an unconditional private-IP
// guard: the dial refuses loopback / RFC1918 / link-local / metadata addresses
// no matter how ALLOW_PRIVATE_NETWORKING is set, so a caller-supplied URL
// (the vision bridge's remote image fetch) cannot walk the gateway into the
// internal network. It keeps the operator's egress proxy: t.Proxy is the
// ambient resolver and the dialer exempts that proxy endpoint, so a local
// CONNECT proxy or sidecar still works — only the private *target* is refused.
func NewStrictSafeTransport() *http.Transport {
	t := constants.DefaultHTTPTransportConfig.NewTransport()
	t.Proxy = proxyFromEnvironment
	t.DialContext = newStrictSafeDialer(ambientProxyAllowlist()).DialContext
	return t
}

// NewDirectSafeTransport is NewSafeTransport with the proxy disabled: it dials
// the target from the host's own address even when the environment names a
// proxy. Only callers whose PURPOSE is escaping an ambient proxy —
// FallbackTransport's direct leg and replayDirect — may use it; everything else
// goes through NewSafeTransport so the operator's egress path is honoured.
//
// Deliberately built WITHOUT touching ambientProxyAllowlist: package-init
// callers (directProxyClient) would otherwise fire http.ProxyFromEnvironment's
// once-cache before main() ran viper's .env sync, freezing an empty ambient
// view for the whole process. A transport that never proxies needs no proxy
// endpoint allowlist, so the plain safe dialer is exact here.
func NewDirectSafeTransport() *http.Transport {
	t := constants.DefaultHTTPTransportConfig.NewTransport()
	t.DialContext = newSafeDialerForProxy(nil).DialContext
	return t
}

// DialableProxyScheme reports whether scheme names a proxy protocol the
// standard transport can dial. Go's http.Transport speaks HTTP CONNECT
// (http/https) and, natively, SOCKS5 (socks5/socks5h) — no external client and
// no custom DialContext is involved.
//
// Callers use it to decide whether to install a proxy at all, so an
// unrecognised scheme is refused where the URL is read rather than surfacing as
// a dial-time failure after the connection has been committed to it.
func DialableProxyScheme(scheme string) bool {
	switch strings.ToLower(strings.TrimSpace(scheme)) {
	case "http", "https", "socks5", "socks5h":
		return true
	}
	return false
}

// ProxyURLDialable reports whether proxyURL names a scheme the standard
// transport can dial.
func ProxyURLDialable(proxyURL string) bool {
	u, err := url.Parse(strings.TrimSpace(proxyURL))
	if err != nil || u.Host == "" {
		return false
	}
	return DialableProxyScheme(u.Scheme)
}

// NewSafeTransportForProxy returns NewSafeTransport's transport for a caller
// that installs its own proxy: the proxy is set on the transport and its
// endpoint is exempted from the private-IP guard. An empty, unparseable, or
// undialable proxyURL falls back to the ambient path, so a malformed pool URL
// cannot silently turn into a direct dial, and a scheme the transport cannot
// speak is refused here instead of failing at dial time.
func NewSafeTransportForProxy(proxyURL string) *http.Transport {
	t := constants.DefaultHTTPTransportConfig.NewTransport()
	if proxyURL != "" {
		if u, err := url.Parse(proxyURL); err == nil && u.Host != "" && DialableProxyScheme(u.Scheme) {
			t.Proxy = http.ProxyURL(u)
			t.DialContext = newSafeDialerForProxy(newProxyAllowlist(u.Host)).DialContext
			return t
		}
	}
	t.DialContext = newSafeDialerForProxy(ambientProxyAllowlist()).DialContext
	return t
}
