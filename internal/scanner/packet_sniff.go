package scanner

import (
	"encoding/binary"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Ethernet / ARP wire constants.
const (
	etherHeaderLen = 14
	etherTypeARP   = 0x0806
	arpPacketLen   = 28 // IPv4-over-Ethernet ARP: 8-byte header + 2×(6+4)
)

// ARPPacket is the sender/target pair decoded from one ARP request or reply
// frame. For presence evidence the sender (spa/sha) is the device that sent
// the frame.
type ARPPacket struct {
	Operation uint16 // 1 = request, 2 = reply
	SenderIP  string
	SenderMAC string
	TargetIP  string
	TargetMAC string
}

// ParseARPFrame parses an Ethernet frame carrying an IPv4 ARP packet (EtherType
// 0x0806). It returns ok=false for anything else (non-ARP, VLAN-tagged,
// truncated frames, malformed hardware/protocol address sizes). It never
// panics on arbitrary bytes.
func ParseARPFrame(frame []byte) (ARPPacket, bool) {
	if len(frame) < etherHeaderLen+arpPacketLen {
		return ARPPacket{}, false
	}
	if binary.BigEndian.Uint16(frame[12:14]) != etherTypeARP {
		return ARPPacket{}, false
	}
	arp := frame[etherHeaderLen:]
	htype := binary.BigEndian.Uint16(arp[0:2])
	ptype := binary.BigEndian.Uint16(arp[2:4])
	hlen := arp[4]
	plen := arp[5]
	// Only Ethernet + IPv4 (6-byte MAC, 4-byte IPv4) is handled.
	if htype != 1 || ptype != 0x0800 || hlen != 6 || plen != 4 {
		return ARPPacket{}, false
	}
	return ARPPacket{
		Operation: binary.BigEndian.Uint16(arp[6:8]),
		SenderMAC: macFromBytes(arp[8:14]),
		SenderIP:  ipv4FromBytes(arp[14:18]),
		TargetMAC: macFromBytes(arp[18:24]),
		TargetIP:  ipv4FromBytes(arp[24:28]),
	}, true
}

func macFromBytes(b []byte) string {
	return strings.ToLower(strings.Join([]string{
		hex2(b[0]), hex2(b[1]), hex2(b[2]), hex2(b[3]), hex2(b[4]), hex2(b[5]),
	}, ":"))
}

func ipv4FromBytes(b []byte) string {
	return netip.AddrFrom4([4]byte{b[0], b[1], b[2], b[3]}).String()
}

func hex2(v byte) string {
	const digits = "0123456789abcdef"
	return string([]byte{digits[v>>4], digits[v&0x0f]})
}

// PresenceSighting is a positive presence observation extracted from passive
// traffic (ARP): a LAN device's IP+MAC pair. Source identifies the mechanism
// ("arp-sniff").
type PresenceSighting struct {
	IP     string
	MAC    string
	Source string
}

// ARPPresenceFilter converts a parsed ARP frame into a presence sighting for
// the sending device (spa/sha), using the same filtering rules as the neighbor
// table / probe path: IPv4 inside the LAN subnet, unicast MAC, not ourselves,
// not ignored addresses. ARP requests and replies both count as evidence that
// the sender is alive at L2.
func ARPPresenceFilter(pkt ARPPacket, subnet, selfIP, selfMAC string) (PresenceSighting, bool) {
	if pkt.Operation != 1 && pkt.Operation != 2 {
		return PresenceSighting{}, false
	}
	ip, err := netip.ParseAddr(strings.TrimSpace(pkt.SenderIP))
	if err != nil || !ip.Is4() || IsIgnoredIPv4(ip) {
		return PresenceSighting{}, false
	}
	if subnet != "" {
		p, perr := netip.ParsePrefix(subnet)
		if perr != nil || !p.Contains(ip) {
			return PresenceSighting{}, false
		}
	}
	mac, merr := NormalizeMAC(pkt.SenderMAC)
	if merr != nil || mac == "" || IsZeroMAC(mac) || IsBroadcastMAC(mac) || IsMulticastMAC(mac) {
		return PresenceSighting{}, false
	}
	if selfMAC != "" && mac == strings.ToLower(selfMAC) {
		return PresenceSighting{}, false
	}
	if selfIP != "" && ip.String() == selfIP {
		return PresenceSighting{}, false
	}
	return PresenceSighting{IP: ip.String(), MAC: mac, Source: "arp-sniff"}, true
}

// PresenceRateLimiter bounds how often the same key (device IP or MAC) may
// trigger an ingest/confirm action from passive traffic. At most one action
// per Interval per key. It is safe for concurrent use and prunes old entries
// when the map grows beyond pruneAt.
type PresenceRateLimiter struct {
	Interval time.Duration
	// Now is overridable for tests (nil = time.Now).
	Now func() time.Time

	mu      sync.Mutex
	last    map[string]time.Time
	pruneAt int
}

// NewPresenceRateLimiter returns a limiter allowing one action per interval
// per key. A non-positive interval defaults to 5s.
func NewPresenceRateLimiter(interval time.Duration) *PresenceRateLimiter {
	if interval <= 0 {
		interval = 5 * time.Second
	}
	return &PresenceRateLimiter{Interval: interval, last: map[string]time.Time{}, pruneAt: 2048}
}

// Allow reports whether an action for key is allowed now and records it if so.
func (l *PresenceRateLimiter) Allow(key string) bool {
	if l == nil || key == "" {
		return false
	}
	now := time.Now()
	if l.Now != nil {
		now = l.Now()
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		l.last = map[string]time.Time{}
	}
	if t, ok := l.last[key]; ok && now.Sub(t) < l.Interval {
		return false
	}
	if len(l.last) > l.pruneAt {
		for k, t := range l.last {
			if now.Sub(t) >= l.Interval {
				delete(l.last, k)
			}
		}
	}
	l.last[key] = now
	return true
}
