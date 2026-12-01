package transparent

import (
	"net/netip"
	"strings"
)

// normalizeCIDR trims and validates an IPv4 address/CIDR, appending /32 to a
// bare address. Returns "" if it isn't a valid IPv4 address or prefix.
func normalizeCIDR(s string) string {
	if p, ok := ParseIPv4Prefix(s); ok {
		return p.String()
	}
	return ""
}

// ParseIPv4Prefix accepts the same prefix and bare-address notation as the firewall.
func ParseIPv4Prefix(s string) (netip.Prefix, bool) {
	s = strings.TrimSpace(s)
	if a, err := netip.ParseAddr(s); err == nil && a.Is4() {
		return netip.PrefixFrom(a, 32), true
	}
	p, err := netip.ParsePrefix(s)
	return p, err == nil && p.Addr().Is4()
}

func dedup(in []string) []string {
	seen := make(map[string]struct{}, len(in))
	out := in[:0]
	for _, v := range in {
		if v == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}
	return out
}
