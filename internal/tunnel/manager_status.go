package tunnel

import (
	"context"
	net "net"
	"net/netip"
	neturl "net/url"
	"strings"
)

// Status reports the tunnel as the dashboard sees it.
//
// settingsURL is the URL the handler persisted on the last successful enable.
// It is the fallback for the state file rather than the primary source: the
// file is what the running process wrote, but a tunnel enabled by an earlier
// version of this binary — or by the upstream Node implementation, which
// shares the data dir — has a settings row and no state file this package
// recognises.
//
// Running is a process probe, not a settings flag: a stored URL with no live
// process is a dead tunnel, and reporting it as running would send the
// operator's traffic into nothing.
func Status(settingsEnabled bool, settingsURL, customDomain string) TunnelStatus {
	st := LoadState()
	mode := ModeQuick
	shortID := ""
	tunnelURL := ""
	if st != nil {
		mode = st.Mode
		if mode == "" {
			mode = ModeQuick
		}
		shortID = st.ShortID
		tunnelURL = st.TunnelURL
	}
	if tunnelURL == "" {
		tunnelURL = settingsURL
	}

	running := false
	if settingsEnabled {
		running = IsRunning()
	}

	public := ""
	if shortID != "" {
		public = publicURL(shortID)
	}
	if mode == ModeNamed || mode == ModeAuto {
		// A named tunnel's endpoint is the operator's hostname. Reporting the
		// worker alias alongside it would offer a URL that resolves to
		// nothing, so the custom domain replaces it rather than sitting next
		// to it.
		if customDomain != "" {
			tunnelURL = normaliseDomain(customDomain)
		}
		public = tunnelURL
	}

	return TunnelStatus{
		Enabled:         settingsEnabled && running,
		SettingsEnabled: settingsEnabled,
		TunnelURL:       tunnelURL,
		ShortID:         shortID,
		PublicURL:       public,
		Running:         running,
		Mode:            mode,
		CustomDomain:    customDomain,
		PreviousURL:     st.previousURL(),
		RotatedAt:       st.rotatedAt(),
		State:           connectionState(settingsEnabled, running, tunnelURL),
	}
}

func connectionState(settingsEnabled, running bool, url string) string {
	if !settingsEnabled {
		return "off"
	}
	if !running {
		return "error"
	}
	if url == "" {
		return "connecting"
	}
	if ProbeURLAlive(context.Background(), url) {
		return "connected"
	}
	return "connecting"
}

func diagnoseHostname(ctx context.Context, rawURL string) string {
	host, err := hostFromURL(rawURL)
	if err != nil {
		return "hostname could not be parsed: " + err.Error()
	}
	if !resolveDNS(ctx, host) {
		return "hostname does not resolve — the DNS record is missing, or it has not propagated yet"
	}

	// A hostname that resolves but is not on Cloudflare is the signature of a
	// record pointing somewhere else: an old server, a parked domain, or a
	// CNAME at the wrong target.
	addrs, err := net.DefaultResolver.LookupHost(ctx, host)
	if err != nil || len(addrs) == 0 {
		return ""
	}
	for _, addr := range addrs {
		ip, parseErr := netip.ParseAddr(strings.TrimSpace(addr))
		if parseErr != nil {
			continue
		}
		if isCloudflareIP(ip.Unmap()) {
			return ""
		}
	}
	return "hostname resolves but not to Cloudflare — the DNS record points somewhere else, so the tunnel will never receive the traffic"
}

var cloudflareRanges = func() []netip.Prefix {
	cidrs := []string{
		"173.245.48.0/20",
		"103.21.244.0/22",
		"103.22.200.0/22",
		"103.31.4.0/22",
		"141.101.64.0/18",
		"108.162.192.0/18",
		"190.93.240.0/20",
		"188.114.96.0/20",
		"197.234.240.0/22",
		"198.41.128.0/17",
		"162.158.0.0/15",
		"104.16.0.0/13",
		"104.24.0.0/14",
		"172.64.0.0/13",
		"131.0.72.0/22",
	}
	out := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(c); err == nil {
			out = append(out, p)
		}
	}
	return out
}()

func isCloudflareIP(ip netip.Addr) bool {
	for _, p := range cloudflareRanges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

func publicURL(shortID string) string {
	if shortID == "" {
		return ""
	}
	return "https://r" + shortID + ".abc-tunnel.us"
}

func normaliseDomain(domain string) string {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return ""
	}
	if !strings.Contains(domain, "://") {
		domain = "https://" + domain
	}
	u, err := neturl.Parse(domain)
	if err != nil || u.Hostname() == "" {
		// Unparseable input is passed through untouched rather than guessed
		// at: the health check will fail with the operator's own text in the
		// error, which is more useful than a silently rewritten hostname.
		return domain
	}
	return "https://" + u.Hostname()
}

func normaliseProtocol(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "quic":
		return "quic"
	case "auto":
		return "auto"
	default:
		return "http2"
	}
}
