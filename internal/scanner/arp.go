package scanner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"
	"time"

	"github.com/mdlayher/arp"
)

// ARPScanner performs active ARP discovery on the LAN interface. It needs
// CAP_NET_RAW (the raw AF_PACKET socket on Linux); without it, opening the
// socket fails with an error wrapping ErrCapabilityUnavailable.
type ARPScanner struct {
	Info InterfaceInfo
	// Gap is the pacing interval between ARP requests during a subnet scan.
	// Default 5ms.
	Gap time.Duration
	// Timeout is how long to wait for replies after sending requests.
	// Default 2s.
	Timeout time.Duration
	// dial is overridable for tests.
	dial func() (*arp.Client, error)
}

// NewARPScanner creates an ARP scanner bound to the described interface.
func NewARPScanner(info InterfaceInfo) *ARPScanner {
	return &ARPScanner{Info: info, Gap: 5 * time.Millisecond, Timeout: 2 * time.Second}
}

func (s *ARPScanner) client() (*arp.Client, error) {
	if s.dial != nil {
		return s.dial()
	}
	ifi, err := net.InterfaceByName(s.Info.Name)
	if err != nil {
		return nil, fmt.Errorf("scanner: ARP: interface %q: %w", s.Info.Name, err)
	}
	c, err := arp.Dial(ifi)
	if err != nil {
		return nil, fmt.Errorf("%w: ARP socket: %v", ErrCapabilityUnavailable, err)
	}
	return c, nil
}

// CheckCapability tries to open an ARP socket (and closes it again).
func (s *ARPScanner) CheckCapability() error {
	c, err := s.client()
	if err != nil {
		return err
	}
	return c.Close()
}

// Scan implements Scanner: it runs a paced ARP sweep of the configured subnet.
func (s *ARPScanner) Scan(ctx context.Context) ([]Observation, error) {
	return s.ScanSubnet(ctx, s.Info.Subnet)
}

// ScanSubnet sends ARP requests for every host address in subnet except the
// network, broadcast and our own address, paced by Gap, and collects ARP
// packets received until Timeout elapses. Returns one observation per unique
// sender MAC (a reply's IP takes priority over a merely observed sender).
func (s *ARPScanner) ScanSubnet(ctx context.Context, subnet string) ([]Observation, error) {
	p, err := netip.ParsePrefix(subnet)
	if err != nil {
		return nil, fmt.Errorf("scanner: ARP scan: invalid subnet %q: %w", subnet, err)
	}
	targets := HostIPs(p)
	if len(targets) == 0 {
		return nil, fmt.Errorf("scanner: ARP scan: subnet %s too small", subnet)
	}
	return s.probeIPs(ctx, targets, s.Gap, s.Timeout, true)
}

// Probe sends one ARP request per IP and waits up to timeout for replies.
// Returns observations with Confirmed=true.
func (s *ARPScanner) Probe(ctx context.Context, ips []string, timeout time.Duration) ([]Observation, error) {
	targets, err := parseIPs(ips)
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = time.Second
	}
	return s.probeIPs(ctx, targets, 2*time.Millisecond, timeout, false)
}

func (s *ARPScanner) probeIPs(ctx context.Context, targets []netip.Addr, gap, timeout time.Duration, allowObserved bool) ([]Observation, error) {
	if gap <= 0 {
		gap = 5 * time.Millisecond
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	client, err := s.client()
	if err != nil {
		return nil, err
	}
	defer client.Close()

	selfIP, _ := netip.ParseAddr(s.Info.IP)
	selfMAC := normMACString(s.Info.MAC)

	var (
		mu         sync.Mutex
		byMAC      = map[string]Observation{}
		repliedIP  = map[string]bool{}
		macOrder   []string
		hasReplies = false
	)
	record := func(ip, mac string, replied bool) {
		if mac == "" || mac == selfMAC || IsZeroMAC(mac) || IsBroadcastMAC(mac) || IsMulticastMAC(mac) {
			return
		}
		if ip == "" || ip == selfIP.String() {
			return
		}
		a, ok := ParseIdentityIP(ip)
		if !ok {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		obs, exists := byMAC[mac]
		if replied {
			if !repliedIP[mac] {
				hasReplies = true
			}
			// A reply is authoritative for this MAC's current IP.
			obs = Observation{
				MAC: mac, IP: a.String(), Confirmed: true, Source: "arp",
				IsGateway: a.String() == s.Info.Gateway,
			}
			repliedIP[mac] = true
			if !exists {
				macOrder = append(macOrder, mac)
			}
			byMAC[mac] = obs
			return
		}
		if !allowObserved || exists {
			return
		}
		if !hasReplies {
			macOrder = append(macOrder, mac)
			byMAC[mac] = Observation{MAC: mac, IP: a.String(), Confirmed: true, Source: "arp"}
		}
	}

	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			if readCtx.Err() != nil {
				return
			}
			// arp.Client.Read has no context parameter; bound it with a read
			// deadline just after the context deadline.
			dl, _ := readCtx.Deadline()
			_ = client.SetReadDeadline(dl.Add(50 * time.Millisecond))
			pkt, _, err := client.Read()
			if err != nil {
				return
			}
			if pkt == nil || !pkt.SenderIP.IsValid() {
				continue
			}
			srcMAC := normMACString(pkt.SenderHardwareAddr.String())
			record(pkt.SenderIP.String(), srcMAC, pkt.Operation == arp.OperationReply)
		}
	}()

	// Send requests paced by gap, stopping if the context is canceled.
	for i, ip := range targets {
		if ctx.Err() != nil {
			break
		}
		if ip == selfIP {
			continue
		}
		if err := client.Request(ip); err != nil {
			// A send error mid-sweep is usually transient; stop early and
			// return what we have.
			break
		}
		if i < len(targets)-1 {
			select {
			case <-ctx.Done():
			case <-time.After(gap):
			}
		}
	}

	// Wait for the read window (or context cancel).
	select {
	case <-readDone:
	case <-ctx.Done():
	}
	_ = client.SetReadDeadline(time.Now())

	mu.Lock()
	defer mu.Unlock()
	out := make([]Observation, 0, len(macOrder))
	for _, mac := range macOrder {
		out = append(out, byMAC[mac])
	}
	return out, nil
}

func normMACString(raw string) string {
	m, err := NormalizeMAC(raw)
	if err != nil {
		return ""
	}
	return m
}

// HostIPs returns all usable host addresses of an IPv4 prefix (excluding the
// network address and the subnet broadcast). /31 returns both addresses and
// /32 returns the single address.
func HostIPs(p netip.Prefix) []netip.Addr {
	p = p.Masked()
	if !p.IsValid() || !p.Addr().Is4() {
		return nil
	}
	bits := p.Bits()
	if bits >= 32 {
		return []netip.Addr{p.Addr()}
	}
	start := ipToUint32(p.Addr())
	size := uint64(1) << (32 - bits)
	if bits <= 30 {
		start++
		size -= 2
	}
	out := make([]netip.Addr, 0, size)
	for i := uint64(0); i < size; i++ {
		out = append(out, uint32ToIP(uint32(uint64(start)+i)))
	}
	return out
}

func ipToUint32(a netip.Addr) uint32 {
	b := a.As4()
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

func uint32ToIP(v uint32) netip.Addr {
	return netip.AddrFrom4([4]byte{byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)})
}

func parseIPs(ips []string) ([]netip.Addr, error) {
	out := make([]netip.Addr, 0, len(ips))
	for _, raw := range ips {
		a, ok := ParseIdentityIP(raw)
		if !ok {
			continue
		}
		out = append(out, a)
	}
	if len(out) == 0 {
		return nil, errors.New("scanner: no valid target IPs")
	}
	return out, nil
}
