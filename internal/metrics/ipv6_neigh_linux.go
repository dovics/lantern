//go:build linux

package metrics

import (
	"strings"

	"github.com/vishvananda/netlink"
)

// listIPv6Neighbors reads the kernel IPv6 neighbor table via netlink
// (NeighList with FAMILY_V6), the same source as `ip -6 neigh`.
func listIPv6Neighbors() ([]V6Neighbor, error) {
	neighs, err := netlink.NeighList(0, netlink.FAMILY_V6)
	if err != nil {
		return nil, err
	}
	names := map[int]string{}
	if links, lerr := netlink.LinkList(); lerr == nil {
		for _, l := range links {
			names[l.Attrs().Index] = l.Attrs().Name
		}
	}
	out := make([]V6Neighbor, 0, len(neighs))
	for _, n := range neighs {
		if n.Family != netlink.FAMILY_V6 || n.IP == nil || n.IP.To4() != nil {
			continue
		}
		state := "UNKNOWN"
		switch {
		case n.State&netlink.NUD_FAILED != 0:
			state = "FAILED"
		case n.State&netlink.NUD_INCOMPLETE != 0:
			state = "INCOMPLETE"
		case n.State&netlink.NUD_REACHABLE != 0:
			state = "REACHABLE"
		case n.State&netlink.NUD_STALE != 0:
			state = "STALE"
		case n.State&netlink.NUD_DELAY != 0:
			state = "DELAY"
		case n.State&netlink.NUD_PROBE != 0:
			state = "PROBE"
		case n.State&netlink.NUD_PERMANENT != 0:
			state = "PERMANENT"
		case n.State&netlink.NUD_NOARP != 0:
			state = "NOARP"
		}
		out = append(out, V6Neighbor{
			MAC:   strings.ToLower(n.HardwareAddr.String()),
			Addr:  n.IP.String(),
			Iface: names[n.LinkIndex],
			State: state,
		})
	}
	return out, nil
}
