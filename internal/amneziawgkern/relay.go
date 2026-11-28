package amneziawgkern

import (
	"cmp"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/mhsanaei/3x-ui/v3/internal/amneziawg"
)

// Only packets authenticated by this WireGuard device can hit this chain.
// Longer AllowedIPs wins; the last installed peer owns an equal prefix.
func relayChain(inst amneziawg.Instance, name string) string {
	owners := map[netip.Prefix]bool{}
	routed := false
	for _, p := range inst.Peers {
		for _, raw := range p.AllowedIPs {
			prefix, err := netip.ParsePrefix(raw)
			if err != nil {
				addr, err := netip.ParseAddr(raw)
				if err != nil {
					continue
				}
				prefix = netip.PrefixFrom(addr, addr.BitLen())
			}
			use := inst.RouteThroughXray || p.RouteThroughXray || prefix.Addr().Is6()
			owners[prefix.Masked()] = use
			routed = routed || use
		}
	}
	if !routed {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, " chain peer_input { type filter hook prerouting priority raw; policy accept;\n  iifname != %q return\n", name)
	if inst.RouteThroughXray {
		b.WriteString("  drop\n")
	} else {
		prefixes := make([]netip.Prefix, 0, len(owners))
		for p := range owners {
			prefixes = append(prefixes, p)
		}
		slices.SortFunc(prefixes, func(a, b netip.Prefix) int {
			if c := cmp.Compare(b.Bits(), a.Bits()); c != 0 {
				return c
			}
			return a.Addr().Compare(b.Addr())
		})
		for _, p := range prefixes {
			family := "ip"
			if p.Addr().Is6() {
				family = "ip6"
			}
			action := "return"
			if owners[p] {
				action = "drop"
			}
			fmt.Fprintf(&b, "  %s saddr %s %s\n", family, p, action)
		}
	}
	b.WriteString(" }\n")
	return b.String()
}

func relayTransaction(name, chain string) string {
	table := "xui_relay_" + strings.ReplaceAll(name, "-", "_")
	tx := fmt.Sprintf("add table inet %s\ndelete table inet %s\n", table, table)
	if chain != "" {
		tx += fmt.Sprintf("table inet %s {\n%s}\n", table, chain)
	}
	return tx
}
