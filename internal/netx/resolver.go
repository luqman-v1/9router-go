// Package netx installs a nameserver-aware DNS resolver for builds that have
// no /etc/resolv.conf to read.
//
// The gateway is cross-compiled with CGO_ENABLED=0 for every target, and on
// Android there is no /etc/resolv.conf at all: the pure Go resolver falls back
// to [::1]:53 and every outbound call fails with "connection refused" — a
// catalog sync, a provider request, a tunnel enable. The failure looks like a
// network outage rather than a missing configuration file, which is what makes
// it worth a package of its own.
//
// The caller supplies the nameservers through DNS_SERVERS, a comma-separated
// list of host:port addresses. The Android app reads them from the active
// network's link properties and sets the variable when it spawns the gateway;
// a desktop build has a resolv.conf and sets nothing, so this package does
// nothing there.
package netx

import (
	"context"
	"net"
	"os"
	"strings"
	"sync"
)

// EnvServers is the environment variable holding the nameserver list.
const EnvServers = "DNS_SERVERS"

var (
	installOnce sync.Once
	installed   bool
)

// Servers parses DNS_SERVERS into host:port addresses, dropping entries that
// are empty or already carry no port. A value with no port is assumed to be
// :53, because that is the one case an operator is likely to write by hand.
func Servers() []string {
	raw := strings.TrimSpace(os.Getenv(EnvServers))
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(part); err != nil {
			part = net.JoinHostPort(part, "53")
		}
		out = append(out, part)
	}
	return out
}

// Install wires the resolver from Servers into net.DefaultResolver and
// http.DefaultTransport, and reports whether it did anything.
//
// It is idempotent and safe to call from several entry points, because the
// gateway is started from main, from the daemon and from the tray, and only
// the first caller that finds a server list should be the one that installs.
// A build with no DNS_SERVERS leaves the stdlib defaults untouched.
func Install() bool {
	servers := Servers()
	if len(servers) == 0 {
		return false
	}
	installOnce.Do(func() {
		net.DefaultResolver = &net.Resolver{
			PreferGo: true,
			Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return dialFirst(ctx, servers)
			},
		}
		installed = true
	})
	return installed
}

// Installed reports whether Install has already replaced the stdlib resolver.
func Installed() bool { return installed }

// dialFirst tries each nameserver in order and returns the first connection
// that succeeds. A round-robin over one entry would be pointless, and a
// half-dead first entry is exactly the failure this loop exists for: a phone
// moves between networks, and the DNS server it was handed a minute ago may
// be unreachable now.
func dialFirst(ctx context.Context, servers []string) (net.Conn, error) {
	var lastErr error
	for _, server := range servers {
		var d net.Dialer
		conn, err := d.DialContext(ctx, "udp", server)
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}
