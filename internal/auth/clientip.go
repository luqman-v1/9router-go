package auth

import (
	"crypto/subtle"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
)

func ParseCIDRList(raw string) []netip.Prefix {
	var list []netip.Prefix
	for _, part := range strings.Split(raw, ",") {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		if p, err := netip.ParsePrefix(s); err == nil {
			list = append(list, p)
			continue
		}
		if addr, err := netip.ParseAddr(s); err == nil {
			addr = addr.Unmap()
			bits := 32
			if addr.Is6() {
				bits = 128
			}
			list = append(list, netip.PrefixFrom(addr, bits))
		}
	}
	return list
}

// defaultCloudflareCIDRStrings are the standard Cloudflare CIDR ranges.
var defaultCloudflareCIDRStrings = []string{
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
	"2400:cb00::/32",
	"2606:4700::/32",
	"2803:f800::/32",
	"2405:b500::/32",
	"2405:8100::/32",
	"2a06:98c0::/29",
	"2c0f:f248::/32",
}

// defaultTrustedCIDRStrings are the default loopback and private ranges.
var defaultTrustedCIDRStrings = []string{
	"127.0.0.0/8",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"169.254.0.0/16",
	"::1/128",
	"fc00::/7",
	"fe80::/10",
}

func parsePrefixList(cidrs []string) []netip.Prefix {
	res := make([]netip.Prefix, 0, len(cidrs))
	for _, c := range cidrs {
		if p, err := netip.ParsePrefix(c); err == nil {
			res = append(res, p)
		}
	}
	return res
}

// The constant lists are parsed once; LoginClientIP/ClientCountry sit on the
// request hot path and used to re-parse them per call (issue #2837). The
// returned slices are shared — callers must not mutate them.
var (
	cfCIDRsOnce        sync.Once
	cfCIDRsParsed      []netip.Prefix
	defaultTrustOnce   sync.Once
	defaultTrustParsed []netip.Prefix
)

// DefaultCloudflareCIDRs returns standard Cloudflare CIDRs (both IPv4 and IPv6).
func DefaultCloudflareCIDRs() []netip.Prefix {
	cfCIDRsOnce.Do(func() { cfCIDRsParsed = parsePrefixList(defaultCloudflareCIDRStrings) })
	return cfCIDRsParsed
}

// DefaultTrustedProxies returns default loopback and private CIDRs.
func DefaultTrustedProxies() []netip.Prefix {
	defaultTrustOnce.Do(func() { defaultTrustParsed = parsePrefixList(defaultTrustedCIDRStrings) })
	return defaultTrustParsed
}

// trustedProxiesFor memoizes the last TRUSTED_PROXIES parse keyed by its raw
// value: production sets the env once per process, so only a value change
// (tests flipping env vars) re-parses.
var (
	trustedProxiesMu   sync.Mutex
	trustedProxiesKey  string
	trustedProxiesList []netip.Prefix
)

func trustedProxiesFor(raw string) []netip.Prefix {
	trustedProxiesMu.Lock()
	defer trustedProxiesMu.Unlock()
	if raw == trustedProxiesKey {
		return trustedProxiesList
	}
	trustedProxiesKey = raw
	trustedProxiesList = ParseCIDRList(raw)
	return trustedProxiesList
}

// IsIPInPrefixes checks if unmapped IP matches any prefix.
func IsIPInPrefixes(ip netip.Addr, prefixes []netip.Prefix) bool {
	ip = ip.Unmap()
	for _, p := range prefixes {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// ResolveClientIP resolves client IP from direct socket address and forwarded headers.
func ResolveClientIP(r *http.Request, trustedCIDRs []netip.Prefix, trustCloudflare bool, cfCIDRs []netip.Prefix) string {
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	remoteIP, err := netip.ParseAddr(strings.TrimSpace(remoteHost))
	if err != nil {
		return remoteHost
	}
	remoteIP = remoteIP.Unmap()

	if trustCloudflare && IsIPInPrefixes(remoteIP, cfCIDRs) {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			if addr, err := netip.ParseAddr(cf); err == nil {
				return addr.Unmap().String()
			}
		}
	}

	if !IsIPInPrefixes(remoteIP, trustedCIDRs) {
		return remoteIP.String()
	}

	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		parts := strings.Split(strings.Join(xff, ","), ",")
		for i := len(parts) - 1; i >= 0; i-- {
			raw := strings.TrimSpace(parts[i])
			if raw == "" {
				continue
			}
			addr, err := netip.ParseAddr(raw)
			if err != nil {
				return remoteIP.String() // Fail closed on malformed hop
			}
			addr = addr.Unmap()
			if !IsIPInPrefixes(addr, trustedCIDRs) {
				return addr.String()
			}
		}
	}
	return remoteIP.String()
}

// LoginClientIP buckets login attempts. The stamped x-9r-real-ip is trusted
// only with the per-process peer proof (upstream trustedPeer); a TRUST_PROXY
// or TRUSTED_PROXIES is honored with right-to-left multi-hop CIDR validation.
func LoginClientIP(r *http.Request) string {
	if token := os.Getenv("NINEROUTER_PEER_TOKEN"); token != "" {
		if subtle.ConstantTimeCompare(
			[]byte(r.Header.Get("x-9r-peer-token")),
			[]byte(token),
		) == 1 {
			if ip := strings.TrimSpace(r.Header.Get("x-9r-real-ip")); ip != "" {
				return ip
			}
		}
	}

	var trusted []netip.Prefix
	if raw := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES")); raw != "" {
		trusted = trustedProxiesFor(raw)
	} else if strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_PROXY")), "true") {
		trusted = DefaultTrustedProxies()
	}

	trustCF := strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_CLOUDFLARE")), "true") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_PROXY")), "true")
	cfCIDRs := DefaultCloudflareCIDRs()

	ip := ResolveClientIP(r, trusted, trustCF, cfCIDRs)
	if ip == "" {
		return "unknown"
	}
	return ip
}

// ClientCountry returns the two-letter country code the request claims, for
// the spam ranking's display-only flag (issue #2661, Pro's countryFromHeaders
// behaviour). cf-ipcountry is just as forgeable as cf-connecting-ip, so it is
// read only through the same trust gate that lets a cf-connecting-ip override
// the socket address — TRUST_CLOUDFLARE/TRUST_PROXY plus a remote address
// inside the Cloudflare ranges. Anything else returns "": the capture records
// no country rather than a client-chosen one.
func ClientCountry(r *http.Request) string {
	trustCF := strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_CLOUDFLARE")), "true") ||
		strings.EqualFold(strings.TrimSpace(os.Getenv("TRUST_PROXY")), "true")
	if !trustCF {
		return ""
	}
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	remoteIP, err := netip.ParseAddr(strings.TrimSpace(remoteHost))
	if err != nil || !IsIPInPrefixes(remoteIP.Unmap(), DefaultCloudflareCIDRs()) {
		return ""
	}
	raw := strings.TrimSpace(r.Header.Get("CF-IPCountry"))
	if len(raw) != 2 {
		return ""
	}
	code := strings.ToUpper(raw)
	if code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		return ""
	}
	return code
}
