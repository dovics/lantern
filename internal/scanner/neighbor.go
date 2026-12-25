package scanner

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strings"
	"time"
)

// NeighborEntry is one row of the kernel's IPv4 neighbor (ARP) table.
type NeighborEntry struct {
	IP       string `json:"ip"`
	MAC      string `json:"mac"`
	State    string `json:"state"` // REACHABLE, STALE, DELAY, PROBE, PERMANENT, NOARP, INCOMPLETE, FAILED
	Device   string `json:"device"`
	IsRouter bool   `json:"is_router"`
}

// Reachable reports whether the entry state proves the device is currently
// reachable. STALE entries are cached but not confirmed.
func (e NeighborEntry) Reachable() bool {
	switch strings.ToUpper(e.State) {
	case "REACHABLE", "PERMANENT", "NOARP", "DELAY", "PROBE":
		return true
	default:
		return false
	}
}

// Valid reports whether the entry is a usable unicast device: has a real MAC
// and a non-ignored IPv4 address.
func (e NeighborEntry) Valid() bool {
	if IsZeroMAC(e.MAC) || IsBroadcastMAC(e.MAC) || IsMulticastMAC(e.MAC) {
		return false
	}
	ip, err := netip.ParseAddr(e.IP)
	if err != nil || IsIgnoredIPv4(ip) {
		return false
	}
	return true
}

// NormalizeNeighborState maps kernel NUD states and /proc/net/arp flags to a
// canonical upper-case state name.
//
// /proc/net/arp Flags are ATF_* bit flags (hex): 0x0 = incomplete, 0x2 =
// ATF_COM (resolved), 0x4 = ATF_PERM. Netlink NUD states are passed through as
// their canonical names (REACHABLE, STALE, DELAY, PROBE, PERMANENT, NOARP,
// INCOMPLETE, FAILED).
func NormalizeNeighborState(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	if s == "" {
		return "UNKNOWN"
	}
	if strings.HasPrefix(s, "0X") {
		var flags int
		if _, err := fmt.Sscanf(strings.TrimPrefix(s, "0X"), "%x", &flags); err == nil {
			switch {
			case flags == 0:
				return "INCOMPLETE"
			case flags&0x4 != 0:
				return "PERMANENT"
			case flags&0x2 != 0:
				return "REACHABLE"
			default:
				return "UNKNOWN"
			}
		}
	}
	switch s {
	case "INCOMPLETE", "REACHABLE", "STALE", "DELAY", "PROBE", "PERMANENT", "NOARP", "FAILED":
		return s
	case "NONE":
		return "INCOMPLETE"
	}
	return s
}

// ParseProcNetARP parses /proc/net/arp content into neighbor entries. Rows with
// all-zero MACs (typically INCOMPLETE) and ignored addresses are dropped.
func ParseProcNetARP(content string) []NeighborEntry {
	var out []NeighborEntry
	sc := bufio.NewScanner(strings.NewReader(content))
	first := true
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if first {
			first = false
			continue // header
		}
		fields := strings.Fields(line)
		if len(fields) < 6 {
			continue
		}
		// Format: IP address HW type Flags HW address Mask Device
		ip, mac, flags, dev := fields[0], fields[3], fields[2], fields[5]
		e := NeighborEntry{
			IP:     ip,
			MAC:    strings.ToLower(mac),
			State:  NormalizeNeighborState(flags),
			Device: dev,
		}
		if e.State == "INCOMPLETE" || !e.Valid() {
			continue
		}
		out = append(out, e)
	}
	return out
}

// NeighborTable is the passive neighbor-table source. It prefers netlink
// (gives the NUD state per entry) and falls back to /proc/net/arp.
type NeighborTable struct {
	// ProcPath overrides /proc/net/arp (tests).
	ProcPath string
	// UseProcOnly disables netlink (tests on non-Linux hosts).
	UseProcOnly bool
}

// NewNeighborTable returns a NeighborTable using the default paths.
func NewNeighborTable() *NeighborTable { return &NeighborTable{ProcPath: "/proc/net/arp"} }

// Read returns the IPv4 unicast neighbor entries, filtered to iface (empty =
// all interfaces). Multicast/broadcast/multicast-flag entries are dropped.
func (t *NeighborTable) Read(iface string) ([]NeighborEntry, error) {
	path := t.ProcPath
	if path == "" {
		path = "/proc/net/arp"
	}
	var entries []NeighborEntry
	var nlErr error
	if !t.UseProcOnly {
		entries, nlErr = readNeighborsNetlink(iface)
	}
	if entries != nil {
		return entries, nil
	}
	procEntries, err := readNeighborsProc(path, iface)
	if err != nil {
		if nlErr != nil {
			return nil, fmt.Errorf("scanner: neighbor table: netlink: %v; /proc: %w", nlErr, err)
		}
		return nil, err
	}
	return procEntries, nil
}

func readNeighborsProc(path, iface string) ([]NeighborEntry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("scanner: read %s: %w", path, err)
	}
	all := ParseProcNetARP(string(data))
	out := make([]NeighborEntry, 0, len(all))
	for _, e := range all {
		if iface != "" && e.Device != iface {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// readProcNetRoute reads /proc/net/route.
func readProcNetRoute() (string, error) {
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// Snapshot is the passive view of the LAN at one instant.
type Snapshot struct {
	Entries []NeighborEntry `json:"entries"`
	At      time.Time       `json:"at"`
}

// Scan implements Scanner for the passive neighbor table.
func (t *NeighborTable) Scan(ctx context.Context) ([]Observation, error) { return nil, nil }

// --- exported interface helpers ---

// IPNet4 converts an IPv4 prefix to a *net.IPNet (helper for callers).
func (i InterfaceInfo) IPNet4() *net.IPNet {
	p, err := netip.ParsePrefix(i.Subnet)
	if err != nil {
		return nil
	}
	return &net.IPNet{IP: p.Addr().AsSlice(), Mask: net.CIDRMask(p.Bits(), 32)}
}

// ParseIdentityIP normalizes and validates an IP string.
func ParseIdentityIP(raw string) (netip.Addr, bool) {
	ip, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || !ip.Is4() || IsIgnoredIPv4(ip) {
		return netip.Addr{}, false
	}
	return ip, true
}
