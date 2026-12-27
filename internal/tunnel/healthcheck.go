package tunnel

import (
	"context"
	"fmt"
	net "net"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"9router/proxy/internal/handlerutil"
	"9router/proxy/internal/log"
)

var healthTimeout = 60 * time.Second

const (
	healthInterval = 2 * time.Second
	healthFetch    = 5 * time.Second
	healthDNS      = 2 * time.Second
)

var publicDNSServers = []string{"1.1.1.1:53", "1.0.0.1:53", "8.8.8.8:53"}

// lookupHost asks r for the addresses of hostname. It is a variable so that
// tests don't depend on the DNS of the machine they run on.
var lookupHost = func(ctx context.Context, r *net.Resolver, hostname string) ([]string, error) {
	return r.LookupHost(ctx, hostname)
}

func resolveDNS(ctx context.Context, hostname string) bool {
	return len(resolveHostAddrs(ctx, hostname)) > 0
}

func resolveHostAddrs(ctx context.Context, hostname string) []string {
	if net.ParseIP(hostname) != nil {
		return []string{hostname}
	}
	for _, server := range publicDNSServers {
		if addrs := lookupResolverAddrs(ctx, server, hostname); len(addrs) > 0 {
			return addrs
		}
	}
	return lookupResolverAddrs(ctx, "", hostname)
}

func lookupResolverAddrs(ctx context.Context, server, hostname string) []string {
	ctx, cancel := context.WithTimeout(ctx, healthDNS)
	defer cancel()

	var r *net.Resolver
	if server == "" {
		r = net.DefaultResolver
	} else {
		r = &net.Resolver{
			PreferGo: true,
			Dial: func(dialCtx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(dialCtx, "udp", server)
			},
		}
	}

	addrs, err := lookupHost(ctx, r, hostname)
	if err != nil || len(addrs) == 0 {
		return nil
	}
	return addrs
}

func dialWithPublicDNSFallback(ctx context.Context, network, addr string) (net.Conn, error) {
	d := net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}
	host, port, err := net.SplitHostPort(addr)
	if err != nil || net.ParseIP(host) != nil || strings.EqualFold(host, "localhost") {
		return d.DialContext(ctx, network, addr)
	}
	addrs := resolveHostAddrs(ctx, host)
	if len(addrs) == 0 {
		return d.DialContext(ctx, network, addr)
	}
	var lastErr error
	for _, ip := range addrs {
		conn, dialErr := d.DialContext(ctx, network, net.JoinHostPort(ip, port))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
	}
	return nil, lastErr
}

func newPublicDNSTransport() *http.Transport {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr := base.Clone()
		tr.DialContext = dialWithPublicDNSFallback
		return tr
	}
	return &http.Transport{DialContext: dialWithPublicDNSFallback}
}

func hostFromURL(rawURL string) (string, error) {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return "", fmt.Errorf("tunnel.hostFromURL: %w", err)
	}
	if u.Hostname() == "" {
		return "", fmt.Errorf("tunnel.hostFromURL: %q has no host", rawURL)
	}
	return u.Hostname(), nil
}

// healthPaths are probed in order, and the first one that answers 2xx wins.
//
// The gateway serves `/health` (internal/handlers/router.go, SetupServerRouter),
// while the upstream Next.js implementation serves `/api/health`. Both are
// tried because this binary can sit behind a proxy that rewrites one to the
// other, and because a tunnel created against upstream 9router points at a
// gateway whose route table this package does not control. Probing only one of
// them is what made a working tunnel read as dead: the process was up, the URL
// resolved, and the probe got a 404 for a path the origin never served.
var healthPaths = []string{"/health", "/api/health"}

// LocalPortAlive reports whether something is accepting connections on a local
// port.
//
// It exists for the Tailscale staleness check, which has to tell a port the
// gateway moved off from one it still listens on. The daemon's own status names
// the funnel but never the origin behind it, so the only way to know is to
// knock on the door.
func LocalPortAlive(ctx context.Context, port int) bool {
	if port <= 0 {
		return false
	}
	d := net.Dialer{Timeout: 2 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// ProbeURLAlive reports whether the gateway answers through url.
func ProbeURLAlive(ctx context.Context, url string) bool {
	if url == "" {
		return false
	}
	host, err := hostFromURL(url)
	if err != nil {
		return false
	}
	if !resolveDNS(ctx, host) {
		// A DNS failure is the most common reason a fresh tunnel reads as
		// dead, and it is invisible without this line: the URL is well-formed,
		// the process is up, and nothing in the error says "the hostname did
		// not resolve".
		log.Debug("tunnel", "health probe: DNS did not resolve", "host", host)
		return false
	}

	for _, path := range healthPaths {
		if probePath(ctx, url, path) {
			return true
		}
	}
	log.Debug("tunnel", "health probe: no health path answered", "url", url)
	return false
}

func probePath(ctx context.Context, baseURL, path string) bool {
	ctx, cancel := context.WithTimeout(ctx, healthFetch)
	defer cancel()

	req, err := handlerutil.NewOutboundRequest(ctx, http.MethodGet, baseURL+path, nil)
	if err != nil {
		return false
	}
	resp, err := healthClient.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

var healthClient = &http.Client{
	Timeout:   healthFetch,
	Transport: newPublicDNSTransport(),
	// A tunnel URL redirects once at most; following it is correct here
	// because the redirect target is still the operator's own gateway.
	CheckRedirect: func(*http.Request, []*http.Request) error { return nil },
}

// WaitForHealth polls until the URL answers or the budget runs out. It is the
// difference between "cloudflared started" and "the tunnel actually carries
// traffic" — the process can be alive for many seconds before the edge routes
// to it.
func WaitForHealth(ctx context.Context, url string, cancelled func() bool) error {
	deadline := time.Now().Add(healthTimeout)
	for time.Now().Before(deadline) {
		if cancelled != nil && cancelled() {
			return fmt.Errorf("tunnel.WaitForHealth: cancelled")
		}
		if ProbeURLAlive(ctx, url) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("tunnel.WaitForHealth: %w", ctx.Err())
		case <-time.After(healthInterval):
		}
	}
	return fmt.Errorf("tunnel.WaitForHealth: %s did not become healthy within %ds", url, int(healthTimeout.Seconds()))
}
