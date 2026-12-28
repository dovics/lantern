package scanner

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// NormalizeMAC parses a MAC address in any common format (colon, hyphen, no
// separator, Cisco dotted) and returns it in lower-case colon form
// ("aa:bb:cc:dd:ee:ff"). An empty string returns "".
func NormalizeMAC(raw string) (string, error) {
	raw = strings.TrimSpace(strings.ToLower(raw))
	if raw == "" {
		return "", nil
	}
	// Strip common separators.
	clean := strings.NewReplacer(":", "", "-", "", ".", "", " ", "").Replace(raw)
	if len(clean) != 12 {
		return "", fmt.Errorf("invalid MAC %q", raw)
	}
	for _, r := range clean {
		if !((r >= '0' && r <= '9') || (r >= 'a' && r <= 'f')) {
			return "", fmt.Errorf("invalid MAC %q", raw)
		}
	}
	parts := make([]string, 6)
	for i := 0; i < 6; i++ {
		parts[i] = clean[i*2 : i*2+2]
	}
	return strings.Join(parts, ":"), nil
}

// ParseMACMulti parses comma/space separated MAC addresses.
func ParseMACMulti(raw string) ([]string, error) {
	var out []string
	seen := map[string]bool{}
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n'
	}) {
		m, err := NormalizeMAC(f)
		if err != nil {
			return nil, err
		}
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out, nil
}

// IsBroadcastMAC reports whether mac (lower-case colon form) is ff:ff:ff:ff:ff:ff.
func IsBroadcastMAC(mac string) bool { return strings.ToLower(mac) == "ff:ff:ff:ff:ff:ff" }

// IsZeroMAC reports whether mac is all zeros or empty.
func IsZeroMAC(mac string) bool {
	m := strings.ToLower(strings.TrimSpace(mac))
	return m == "" || m == "00:00:00:00:00:00"
}

// IsMulticastMAC reports whether the I/G (least significant) bit of the first
// octet is set. ff:ff:ff:ff:ff:ff is multicast too, so check broadcast first.
func IsMulticastMAC(mac string) bool {
	m, err := NormalizeMAC(mac)
	if err != nil || len(m) < 2 {
		return false
	}
	b := hexNibble(m[0])<<4 | hexNibble(m[1])
	return b&0x01 != 0
}

// IsLocallyAdministered reports whether the U/L bit of the first octet is set,
// which indicates a randomized / locally assigned MAC (phones commonly use
// these for privacy).
func IsLocallyAdministered(mac string) bool {
	m, err := NormalizeMAC(mac)
	if err != nil || len(m) < 2 {
		return false
	}
	b := hexNibble(m[0])<<4 | hexNibble(m[1])
	return b&0x02 != 0
}

func hexNibble(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10
	}
	return 0
}

// IgnoredInterface reports whether an interface should be skipped when
// auto-detecting the LAN interface: loopback, docker bridges, veth pairs,
// tailscale/zerotier/tun devices and similar virtual interfaces.
func IgnoredInterface(name string) bool {
	switch {
	case name == "" || name == "lo":
		return true
	case name == "docker0", name == "cni0", name == "flannel.1", name == "kube-ipvs0":
		return true
	case name == "tailscale0", name == "zt0" || strings.HasPrefix(name, "zt"):
		return true
	case strings.HasPrefix(name, "veth"), strings.HasPrefix(name, "br-"),
		strings.HasPrefix(name, "virbr"), strings.HasPrefix(name, "tun"),
		strings.HasPrefix(name, "tap"), strings.HasPrefix(name, "wg"),
		strings.HasPrefix(name, "podman"), strings.HasPrefix(name, "dummy"):
		return true
	}
	return false
}

// IsIgnoredIPv4 reports whether an IPv4 address is unsuitable as a device
// identity: multicast (224.0.0.0/4), broadcast, unspecified, loopback, the
// 169.254.0.0/16 link-local range or the reserved 240.0.0.0/4 range.
func IsIgnoredIPv4(ip netip.Addr) bool {
	if !ip.Is4() {
		return true
	}
	a := ip.As4()
	return a[0] == 0 || a[0] == 127 || a[0] >= 224 || (a[0] == 169 && a[1] == 254)
}

// InterfaceInfo describes the LAN interface LANtern is observing.
type InterfaceInfo struct {
	Name         string `json:"name"`
	Index        int    `json:"index"`
	MAC          string `json:"mac"`
	IP           string `json:"ip"`
	PrefixLen    int    `json:"prefix_len"`
	Subnet       string `json:"subnet"`        // CIDR, e.g. 192.168.1.0/24
	Broadcast    string `json:"broadcast"`     // directed broadcast, e.g. 192.168.1.255
	Gateway      string `json:"gateway"`       // default gateway IP, if found
	HardwareAddr string `json:"hardware_addr"` // raw 6-octet string (for internal use)
}

// BroadcastIP returns the directed broadcast address of a prefix.
func BroadcastIP(p netip.Prefix) netip.Addr {
	p = p.Masked()
	if !p.IsValid() {
		return netip.Addr{}
	}
	a := p.Addr().As4()
	bits := p.Bits()
	if bits >= 32 {
		return p.Addr()
	}
	v := uint32(a[0])<<24 | uint32(a[1])<<16 | uint32(a[2])<<8 | uint32(a[3])
	mask := uint32(0xffffffff) << (32 - bits)
	v = v | ^mask
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

// DefaultRouteInfo holds the default gateway interface and next-hop parsed from
// /proc/net/route (independent of netlink, which makes it easy to unit test).
type DefaultRouteInfo struct {
	Interface string
	Gateway   string
	Metric    int
}

// ParseProcNetRoute extracts the preferred IPv4 default route from the contents
// of /proc/net/route (lowest metric wins). Returns ok=false when none exists.
func ParseProcNetRoute(content string) (DefaultRouteInfo, bool) {
	var best DefaultRouteInfo
	found := false
	for _, line := range strings.Split(content, "\n")[1:] { // skip header
		fields := strings.Fields(line)
		if len(fields) < 8 {
			continue
		}
		// Destination 00000000, mask 00000000 => default route.
		if fields[1] != "00000000" || fields[7] != "00000000" {
			continue
		}
		flags := fields[3]
		if !strings.ContainsAny(flags, "U") || flags == "0000" {
			// RTF_UP is 0x1; the column is hex.
			v := 0
			_, _ = fmt.Sscanf(flags, "%x", &v)
			if v&1 == 0 {
				continue
			}
		}
		metric := 0
		_, _ = fmt.Sscanf(fields[6], "%d", &metric)
		gw, ok := parseProcHexIP(fields[2])
		if !ok {
			continue
		}
		if !found || metric < best.Metric {
			best = DefaultRouteInfo{Interface: fields[0], Gateway: gw, Metric: metric}
			found = true
		}
	}
	return best, found
}

// parseProcHexIP converts the little-endian hex IPv4 representation used by
// /proc/net/route (e.g. "0101A8C0") to dotted form ("192.168.1.1").
func parseProcHexIP(s string) (string, bool) {
	var v uint32
	if _, err := fmt.Sscanf(s, "%x", &v); err != nil {
		return "", false
	}
	return netip.AddrFrom4([4]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}).String(), true
}

// DetectInterface resolves the LAN interface to observe. If overrideName is
// non-empty it is used directly; otherwise the interface of the IPv4 default
// route is used (falling back to the first non-ignored interface with an IPv4
// address). subnetOverride, when non-empty, replaces the derived prefix.
func DetectInterface(overrideName, subnetOverride string) (InterfaceInfo, error) {
	if raw, err := readProcNetRoute(); err == nil {
		if def, ok := ParseProcNetRoute(raw); ok {
			if overrideName == "" || overrideName == def.Interface {
				info, err := interfaceInfo(def.Interface, subnetOverride)
				if err == nil {
					info.Gateway = def.Gateway
					return info, nil
				}
				if overrideName != "" {
					return InterfaceInfo{}, err
				}
			}
		}
	}
	if overrideName != "" {
		return interfaceInfo(overrideName, subnetOverride)
	}
	ifaces, err := net.Interfaces()
	if err != nil {
		return InterfaceInfo{}, fmt.Errorf("scanner: list interfaces: %w", err)
	}
	for _, ifi := range ifaces {
		if IgnoredInterface(ifi.Name) || ifi.Flags&net.FlagUp == 0 {
			continue
		}
		info, err := interfaceInfo(ifi.Name, subnetOverride)
		if err == nil {
			return info, nil
		}
	}
	return InterfaceInfo{}, fmt.Errorf("scanner: no usable LAN interface found (set LANTERN_IFACE)")
}

func interfaceInfo(name, subnetOverride string) (InterfaceInfo, error) {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return InterfaceInfo{}, fmt.Errorf("scanner: interface %q: %w", name, err)
	}
	if ifi.Flags&net.FlagUp == 0 {
		return InterfaceInfo{}, fmt.Errorf("scanner: interface %q is down", name)
	}
	addrs, err := ifi.Addrs()
	if err != nil {
		return InterfaceInfo{}, fmt.Errorf("scanner: interface %q addresses: %w", name, err)
	}
	var prefix netip.Prefix
	var ifaceIP netip.Addr
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		v4 := ipnet.IP.To4()
		if v4 == nil {
			continue
		}
		ip, _ := netip.ParseAddr(v4.String())
		if IsIgnoredIPv4(ip) {
			continue
		}
		ones, _ := ipnet.Mask.Size()
		prefix = netip.PrefixFrom(ip, ones)
		ifaceIP = ip
		break
	}
	if subnetOverride != "" {
		p, err := netip.ParsePrefix(subnetOverride)
		if err != nil {
			return InterfaceInfo{}, fmt.Errorf("scanner: invalid LANTERN_SUBNET %q: %w", subnetOverride, err)
		}
		if !p.Addr().Is4() {
			return InterfaceInfo{}, fmt.Errorf("scanner: LANTERN_SUBNET must be IPv4: %q", subnetOverride)
		}
		prefix = p
	}
	if !prefix.IsValid() {
		return InterfaceInfo{}, fmt.Errorf("scanner: interface %q has no usable IPv4 address", name)
	}
	// Default to /24 when the interface prefix is broader than a home LAN
	// (e.g. /16) unless the user explicitly asked for the wider range.
	if subnetOverride == "" && prefix.Bits() < 24 {
		prefix = netip.PrefixFrom(prefix.Addr(), 24)
	}
	// The interface IP is the host's actual address; a LANTERN_SUBNET
	// override only changes the scanned range, not the host address.
	hostIP := ifaceIP
	if !hostIP.IsValid() {
		hostIP = prefix.Addr()
	}
	info := InterfaceInfo{
		Name:         ifi.Name,
		Index:        ifi.Index,
		MAC:          strings.ToLower(ifi.HardwareAddr.String()),
		IP:           hostIP.String(),
		PrefixLen:    prefix.Bits(),
		Subnet:       prefix.Masked().String(),
		Broadcast:    BroadcastIP(prefix).String(),
		HardwareAddr: string(ifi.HardwareAddr),
	}
	return info, nil
}
