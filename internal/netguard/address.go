package netguard

import "net/netip"

// blockedPrefixes are the ranges netip's predicates do not already cover that still lead into a
// local network, to an unroutable destination, or through a translation that can reach either.
var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("::/96"),
	netip.MustParsePrefix("100::/64"),
	netip.MustParsePrefix("2001::/32"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("fec0::/10"),
}

// embeddingPrefixes carry an IPv4 address inside an IPv6 one, which a gateway on the path may
// translate back; the embedded address must be public too.
var embeddingPrefixes = []struct {
	prefix netip.Prefix
	offset int
}{
	{netip.MustParsePrefix("64:ff9b::/96"), 12},
	{netip.MustParsePrefix("64:ff9b:1::/48"), 12},
	{netip.MustParsePrefix("2002::/16"), 2},
}

// publicAddress reports whether an address is somewhere on the public internet rather than in
// the home, on the host itself, or in a range that is not routable at all.
func publicAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() || addr.Zone() != "" ||
		addr.IsLoopback() || addr.IsPrivate() || addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() || addr.IsInterfaceLocalMulticast() ||
		addr.IsMulticast() {
		return false
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(addr) {
			return false
		}
	}
	if addr.Is6() {
		raw := addr.As16()
		for _, embedding := range embeddingPrefixes {
			if embedding.prefix.Contains(addr) {
				embedded := netip.AddrFrom4([4]byte(raw[embedding.offset : embedding.offset+4]))
				return publicAddress(embedded)
			}
		}
	}
	return true
}

// homeAddress reports whether an address is in an RFC 1918 or unique local range, the only
// private ranges an allowed origin may reach; loopback, link-local and translated forms are not.
func homeAddress(addr netip.Addr) bool {
	addr = addr.Unmap()
	return addr.IsValid() && addr.Zone() == "" && addr.IsPrivate()
}
