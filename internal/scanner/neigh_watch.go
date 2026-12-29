package scanner

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"strings"
)

// Netlink neighbor event kinds (RTM_NEWNEIGH / RTM_DELNEIGH).
const (
	NeighborEventNew = "new" // RTM_NEWNEIGH
	NeighborEventDel = "del" // RTM_DELNEIGH
)

// Linux netlink / NUD constants used by the portable message parser. They
// match the kernel ABI and x/sys/unix; duplicated here so this file (and its
// unit tests) build on every platform without importing Linux-only packages.
const (
	rtmNewNeigh   = 28
	rtmDelNeigh   = 29
	nlmsgHdrLen   = 16
	ndMsgLen      = 12
	ndaDst        = 1
	ndaLlAddr     = 2
	nudIncomplete = 0x01
	nudReachable  = 0x02
	nudStale      = 0x04
	nudDelay      = 0x08
	nudProbe      = 0x10
	nudFailed     = 0x20
	nudNoArp      = 0x40
	nudPermanent  = 0x80
	afInet        = 2
)

// NeighborEvent is one decoded RTM_NEWNEIGH / RTM_DELNEIGH message for an IPv4
// neighbor entry.
type NeighborEvent struct {
	Kind     string // "new" | "del"
	Family   uint8
	IfIndex  int
	IP       string
	MAC      string
	State    string // INCOMPLETE, REACHABLE, STALE, DELAY, PROBE, PERMANENT, NOARP, FAILED
	Flags    uint8
	IsRouter bool
}

// NudStateName maps a kernel NUD state bitmask to its canonical upper-case
// name (same vocabulary as the neighbor table reader).
func NudStateName(state uint16) string {
	switch {
	case state&nudIncomplete != 0:
		return "INCOMPLETE"
	case state&nudFailed != 0:
		return "FAILED"
	case state&nudPermanent != 0:
		return "PERMANENT"
	case state&nudNoArp != 0:
		return "NOARP"
	case state&nudReachable != 0:
		return "REACHABLE"
	case state&nudDelay != 0:
		return "DELAY"
	case state&nudProbe != 0:
		return "PROBE"
	case state&nudStale != 0:
		return "STALE"
	default:
		return "UNKNOWN"
	}
}

// ParseNetlinkNeighborMessages decodes every RTM_NEWNEIGH / RTM_DELNEIGH
// message in a netlink recv buffer. Malformed / truncated data is ignored.
func ParseNetlinkNeighborMessages(buf []byte) []NeighborEvent {
	var out []NeighborEvent
	off := 0
	for off+nlmsgHdrLen <= len(buf) {
		l := int(binary.NativeEndian.Uint32(buf[off : off+4]))
		if l < nlmsgHdrLen || off+l > len(buf) {
			break
		}
		if ev, ok := ParseNetlinkNeighborMessage(buf[off : off+l]); ok {
			out = append(out, ev)
		}
		aligned := (l + 3) &^ 3
		if aligned < nlmsgHdrLen {
			break
		}
		off += aligned
	}
	return out
}

// ParseNetlinkNeighborMessage decodes a single netlink message. It returns
// ok=false for other message types (route, link, ...) or truncated data.
func ParseNetlinkNeighborMessage(msg []byte) (NeighborEvent, bool) {
	if len(msg) < nlmsgHdrLen {
		return NeighborEvent{}, false
	}
	l := int(binary.NativeEndian.Uint32(msg[0:4]))
	typ := binary.NativeEndian.Uint16(msg[4:6])
	if typ != rtmNewNeigh && typ != rtmDelNeigh {
		return NeighborEvent{}, false
	}
	if l < nlmsgHdrLen+ndMsgLen || l > len(msg) {
		return NeighborEvent{}, false
	}
	body := msg[nlmsgHdrLen:l]
	ev := NeighborEvent{
		Kind:     NeighborEventNew,
		Family:   body[0],
		IfIndex:  int(int32(binary.NativeEndian.Uint32(body[4:8]))),
		State:    NudStateName(binary.NativeEndian.Uint16(body[8:10])),
		Flags:    body[10],
		IsRouter: body[10]&ntfRouter != 0,
	}
	if typ == rtmDelNeigh {
		ev.Kind = NeighborEventDel
	}
	// Attributes follow the 12-byte ndmsg header.
	for off := ndMsgLen; off+4 <= len(body); {
		alen := int(binary.NativeEndian.Uint16(body[off : off+2]))
		atype := binary.NativeEndian.Uint16(body[off+2 : off+4])
		if alen < 4 || off+alen > len(body) {
			break
		}
		payload := body[off+4 : off+alen]
		switch atype {
		case ndaDst:
			if len(payload) >= 4 {
				ev.IP = netip.AddrFrom4([4]byte{payload[0], payload[1], payload[2], payload[3]}).String()
			}
		case ndaLlAddr:
			if len(payload) >= 6 {
				ev.MAC = fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x",
					payload[0], payload[1], payload[2], payload[3], payload[4], payload[5])
			}
		}
		off += (alen + 3) &^ 3
	}
	if ev.IP == "" {
		return NeighborEvent{}, false
	}
	return ev, true
}

// NeighborEventPositive reports whether the event proves a device is currently
// reachable (REACHABLE / PERMANENT / NOARP — same rule as the probe loop's
// neighbor table confirmation). A DELNEIGH event is never positive.
func NeighborEventPositive(state string) bool {
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "REACHABLE", "PERMANENT", "NOARP":
		return true
	default:
		return false
	}
}

// NeighborEventOfflineHint reports whether the event is weak "maybe gone"
// evidence (DELNEIGH, FAILED, INCOMPLETE) that may schedule an early probe but
// must never flip a device offline by itself.
func NeighborEventOfflineHint(kind, state string) bool {
	if kind == NeighborEventDel {
		return true
	}
	switch strings.ToUpper(strings.TrimSpace(state)) {
	case "FAILED", "INCOMPLETE":
		return true
	default:
		return false
	}
}

// FilterNeighborEvent keeps only IPv4 unicast events on the LAN interface and
// subnet, with a usable MAC. Non-LAN interfaces (docker/tailscale/...), ignored
// addresses, zero/broadcast/multicast MACs are dropped. Positive events
// require a unicast MAC; hint events (DEL / FAILED / INCOMPLETE) may omit it
// (a DELNEIGH message often carries no NDA_LLADDR).
func FilterNeighborEvent(ev NeighborEvent, ifIndex int, subnet string) (NeighborEvent, bool) {
	if ev.Family != afInet {
		return ev, false
	}
	if ifIndex != 0 && ev.IfIndex != ifIndex {
		return ev, false
	}
	if ev.IfIndex <= 0 {
		return ev, false
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(ev.IP))
	if err != nil || !ip.Is4() || IsIgnoredIPv4(ip) {
		return ev, false
	}
	if subnet != "" {
		p, perr := netip.ParsePrefix(subnet)
		if perr != nil || !p.Contains(ip) {
			return ev, false
		}
	}
	ev.IP = ip.String()
	if mac, merr := NormalizeMAC(ev.MAC); merr == nil && mac != "" {
		ev.MAC = mac
	} else {
		ev.MAC = ""
	}
	if ev.MAC != "" && (IsZeroMAC(ev.MAC) || IsBroadcastMAC(ev.MAC) || IsMulticastMAC(ev.MAC)) {
		ev.MAC = ""
	}
	if NeighborEventPositive(ev.State) && ev.MAC == "" {
		return ev, false
	}
	return ev, true
}
