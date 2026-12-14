package capture

import (
	"fmt"
	"net/netip"
	"slices"
	"strings"
)

// excludedRanges are never diverted: LAN, loopback, link-local, CGNAT and
// multicast/broadcast destinations.
var excludedRanges = [][2]string{
	{"10.0.0.0", "10.255.255.255"},
	{"100.64.0.0", "100.127.255.255"},
	{"127.0.0.0", "127.255.255.255"},
	{"169.254.0.0", "169.254.255.255"},
	{"172.16.0.0", "172.31.255.255"},
	{"192.168.0.0", "192.168.255.255"},
}

// BuildFilter returns the WinDivert filter for outbound internet UDP. With
// ports it is limited to those source ports; without, every port matches and
// the capture decides per packet. DNS is never touched.
//
// WinDivert's grammar only allows `not`/`!` in front of a single test
// (TEST := TEST0 | not TEST0), never in front of a parenthesised
// expression, so ranges are excluded as (x < lo or x > hi).
func BuildFilter(ports []uint16, excl []netip.AddrPort) string {
	var b strings.Builder
	b.WriteString("outbound and !loopback and ip and udp and udp.DstPort != 53")
	if len(ports) > 0 {
		b.WriteString(" and (")
		for i, p := range ports {
			if i > 0 {
				b.WriteString(" or ")
			}
			fmt.Fprintf(&b, "udp.SrcPort == %d", p)
		}
		b.WriteString(")")
	}
	for _, r := range excludedRanges {
		fmt.Fprintf(&b, " and (ip.DstAddr < %s or ip.DstAddr > %s)", r[0], r[1])
	}
	b.WriteString(" and ip.DstAddr < 224.0.0.0")
	// relay tunnel ports, grouped per address:
	// (ip.DstAddr != A or (udp.DstPort != p1 and udp.DstPort != p2))
	var addrs []netip.Addr
	byAddr := map[netip.Addr][]uint16{}
	for _, ap := range excl {
		a := ap.Addr().Unmap()
		if !a.Is4() {
			continue
		}
		if _, ok := byAddr[a]; !ok {
			addrs = append(addrs, a)
		}
		if !slices.Contains(byAddr[a], ap.Port()) {
			byAddr[a] = append(byAddr[a], ap.Port())
		}
	}
	for _, a := range addrs {
		fmt.Fprintf(&b, " and (ip.DstAddr != %s or (", a)
		for i, p := range byAddr[a] {
			if i > 0 {
				b.WriteString(" and ")
			}
			fmt.Fprintf(&b, "udp.DstPort != %d", p)
		}
		b.WriteString("))")
	}
	return b.String()
}
