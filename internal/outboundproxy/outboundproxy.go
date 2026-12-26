// Package outboundproxy applies the operator's global outbound proxy
// (settings outboundProxyEnabled/outboundProxyUrl/outboundNoProxy) to the
// gateway's own outbound egress: OAuth token exchanges, per-connection usage
// fetchers and connection probes. It ports 9router-pro's
// src/lib/network/outboundProxy.js + initOutboundProxy.js, which set the
// process env for every outbound call at startup; the Go runtime instead
// builds the transports that honor the proxy, so the control is scoped to
// the shared outbound clients rather than the whole process.
package outboundproxy

import (
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"9router/proxy/internal/log"
)

// allowedSchemes is 9router-pro's ALLOWED_PROXY_SCHEMES
// (outboundProxy.js): http/https/socks5/socks4/socks5h/socks4a. Go's
// http.Transport can dial http(s) and socks5 only; socks5h maps to socks5
// (Go's SOCKS5 dialer resolves names through the proxy, which is what the
// trailing "h" asks for), while socks4/socks4a have no dialer here and fall
// back to direct with a warning.
var allowedSchemes = map[string]bool{
	"http": true, "https": true,
	"socks5": true, "socks4": true, "socks5h": true, "socks4a": true,
}

// current holds the proxy transport built from the last Apply, or nil when
// the proxy is disabled/invalid and egress is direct.
var current atomic.Pointer[http.Transport]

// Apply re-validates the outbound proxy settings and swaps the active
// transport. Called at boot and again by the settings-restore handler, so a
// restored proxy takes effect without a restart.
func Apply(settings map[string]any) {
	enabled, _ := settings["outboundProxyEnabled"].(bool)
	rawURL, _ := settings["outboundProxyUrl"].(string)
	rawURL = strings.TrimSpace(rawURL)
	noProxy, _ := settings["outboundNoProxy"].(string)

	if !enabled || rawURL == "" {
		current.Store(nil)
		return
	}
	// Same injection guard as pro's validateProxyUrl.
	if strings.ContainsAny(rawURL, "\n\r`$") {
		log.Warn("outbound_proxy", "outboundProxyUrl rejected", "reason", "illegal characters")
		current.Store(nil)
		return
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || !allowedSchemes[strings.ToLower(u.Scheme)] {
		log.Warn("outbound_proxy", "outboundProxyUrl rejected", "reason", "scheme not in pro allowlist or not parseable")
		current.Store(nil)
		return
	}
	switch strings.ToLower(u.Scheme) {
	case "socks5h":
		u.Scheme = "socks5"
	case "socks4", "socks4a":
		log.Warn("outbound_proxy", "socks4 proxies have no Go dialer; routing direct", "url", rawURL)
		current.Store(nil)
		return
	}

	entries := parseNoProxy(noProxy)
	proxyURL := u
	current.Store(&http.Transport{
		Proxy: func(req *http.Request) (*url.URL, error) {
			if matchesNoProxy(req.URL.Hostname(), entries) {
				return nil, nil
			}
			return proxyURL, nil
		},
	})
}

// Wrap routes base through the configured outbound proxy when one is active,
// and falls back to base (direct unless base itself says otherwise) when the
// proxy is disabled or was configured invalid.
func Wrap(base http.RoundTripper) http.RoundTripper {
	return &wrapped{base: base}
}

type wrapped struct {
	base http.RoundTripper
}

func (w *wrapped) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt := current.Load(); rt != nil {
		return rt.RoundTrip(req)
	}
	base := w.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(req)
}

// HTTPClient is the bare-client replacement for handlers that used to build
// &http.Client{Timeout: ...} directly: it dials through the outbound proxy
// when one is active.
func HTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{Transport: Wrap(nil), Timeout: timeout}
}

// parseNoProxy splits pro's outboundNoProxy: a comma-separated list of
// hosts/suffixes that always dial direct.
func parseNoProxy(noProxy string) []string {
	var entries []string
	for _, e := range strings.Split(noProxy, ",") {
		e = strings.ToLower(strings.TrimSpace(e))
		if e != "" {
			entries = append(entries, e)
		}
	}
	return entries
}

// matchesNoProxy reports direct dial: "*" blocks every host; otherwise an
// entry matches the exact host or any subdomain of it.
func matchesNoProxy(host string, entries []string) bool {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if host == "" {
		return false
	}
	for _, e := range entries {
		if e == "*" || host == e || strings.HasSuffix(host, "."+e) {
			return true
		}
	}
	return false
}
