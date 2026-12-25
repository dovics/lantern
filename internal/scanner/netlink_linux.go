//go:build linux

package scanner

import (
	"fmt"
	"net"
	"net/netip"
	"strings"

	"github.com/vishvananda/netlink"
)

// NTF_ROUTER is the netlink neighbor flag indicating the neighbor is a router.
const ntfRouter = 0x80

func nudStateName(state int) string {
	switch {
	case state&netlink.NUD_INCOMPLETE != 0:
		return "INCOMPLETE"
	case state&netlink.NUD_FAILED != 0:
		return "FAILED"
	case state&netlink.NUD_PERMANENT != 0:
		return "PERMANENT"
	case state&netlink.NUD_NOARP != 0:
		return "NOARP"
	case state&netlink.NUD_REACHABLE != 0:
		return "REACHABLE"
	case state&netlink.NUD_DELAY != 0:
		return "DELAY"
	case state&netlink.NUD_PROBE != 0:
		return "PROBE"
	case state&netlink.NUD_STALE != 0:
		return "STALE"
	default:
		return "UNKNOWN"
	}
}

// readNeighborsNetlink reads IPv4 neighbors via netlink. It returns nil (and
// a non-nil error) when netlink is unavailable so callers can fall back to
// /proc/net/arp.
func readNeighborsNetlink(iface string) ([]NeighborEntry, error) {
	linkIndex := 0
	if iface != "" {
		ifi, err := net.InterfaceByName(iface)
		if err != nil {
			return nil, fmt.Errorf("scanner: interface %q: %w", iface, err)
		}
		linkIndex = ifi.Index
	}
	neighs, err := netlink.NeighList(linkIndex, netlink.FAMILY_V4)
	if err != nil {
		return nil, fmt.Errorf("scanner: netlink neigh list: %w", err)
	}
	// Map link index -> name for the Device field.
	names := map[int]string{}
	if links, lerr := netlink.LinkList(); lerr == nil {
		for _, l := range links {
			names[l.Attrs().Index] = l.Attrs().Name
		}
	}
	out := make([]NeighborEntry, 0, len(neighs))
	for _, n := range neighs {
		if n.Family != netlink.FAMILY_V4 {
			continue
		}
		if n.IP.To4() == nil {
			continue
		}
		ip, err := netip.ParseAddr(n.IP.String())
		if err != nil || IsIgnoredIPv4(ip) {
			continue
		}
		mac := strings.ToLower(n.HardwareAddr.String())
		e := NeighborEntry{
			IP:       ip.String(),
			MAC:      mac,
			State:    nudStateName(n.State),
			Device:   names[n.LinkIndex],
			IsRouter: n.Flags&ntfRouter != 0,
		}
		if !e.Valid() {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}
