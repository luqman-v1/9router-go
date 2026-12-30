package netguard

import (
	"net"
	"strings"
)

// ParseIP answers the address a literal host names, ignoring an IPv6 zone.
//
// net.ParseIP reports nil for a zoned literal ("::1%lo", "fd00:ec2::254%eth0"),
// so a caller that treats nil as "not an address" skips its check and lets the
// literal through. A zone names the interface a packet leaves by — it changes
// which link the packet uses, never where it is going. Every guard in this
// repository therefore has to read the two forms the same way, which is what
// this function is for; use it instead of net.ParseIP on a host taken from a
// URL or a dial address.
func ParseIP(host string) net.IP {
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	return net.ParseIP(host)
}

var cidrBlocks = func() []*net.IPNet {
	specs := []string{
		"100.64.0.0/10",   // RFC6598 carrier-grade NAT; 100.100.100.200 is Alibaba's metadata service
		"192.0.0.0/24",    // RFC6890 IETF protocol assignments, incl. Oracle's 192.0.0.192 metadata
		"198.18.0.0/15",   // RFC2544 benchmark range, used by some VM host-internal networks
		"192.88.99.0/24",  // deprecated 6to4 relay anycast
		"198.51.100.0/24", // RFC5737 documentation ranges: never a real image host
		"203.0.113.0/24",
		"::/128",         // unspecified
		"64:ff9b:1::/48", // RFC8215 local-use NAT64
		"2001:db8::/32",  // documentation
	}
	blocks := make([]*net.IPNet, 0, len(specs))
	for _, spec := range specs {
		if _, block, err := net.ParseCIDR(spec); err == nil {
			blocks = append(blocks, block)
		}
	}
	return blocks
}()

// IsPrivateOrReserved reports whether an address belongs to loopback, private,
// link-local, cloud-metadata, carrier-grade-NAT, documentation or benchmark
// space — any destination an outbound request has no business reaching unless
// the operator asked for it by name.
func IsPrivateOrReserved(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		if ip4.IsLoopback() || ip4.IsPrivate() || ip4.IsLinkLocalUnicast() ||
			ip4.IsLinkLocalMulticast() || ip4.IsUnspecified() || ip4.IsMulticast() ||
			ip4[0] == 0 {
			return true
		}
	} else if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	for _, block := range cidrBlocks {
		if block.Contains(ip) {
			return true
		}
	}
	return false
}
