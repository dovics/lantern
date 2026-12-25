package scanner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"
)

// ErrInvalidMAC is returned when a Wake-on-LAN target MAC cannot be parsed.
var ErrInvalidMAC = errors.New("scanner: invalid MAC address")

// BuildMagicPacket constructs a Wake-on-LAN magic packet: 6 bytes of 0xFF
// followed by the target MAC repeated 16 times (102 bytes total).
func BuildMagicPacket(mac string) ([]byte, error) {
	norm, err := NormalizeMAC(mac)
	if err != nil || norm == "" {
		return nil, fmt.Errorf("%w: %q", ErrInvalidMAC, mac)
	}
	if IsBroadcastMAC(norm) || IsMulticastMAC(norm) || IsZeroMAC(norm) {
		return nil, fmt.Errorf("%w: %q is not a unicast MAC", ErrInvalidMAC, mac)
	}
	hw, err := net.ParseMAC(norm)
	if err != nil || len(hw) != 6 {
		return nil, fmt.Errorf("%w: %q", ErrInvalidMAC, mac)
	}
	pkt := make([]byte, 0, 102)
	for i := 0; i < 6; i++ {
		pkt = append(pkt, 0xff)
	}
	for i := 0; i < 16; i++ {
		pkt = append(pkt, hw...)
	}
	return pkt, nil
}

// WOLSender sends Wake-on-LAN magic packets over UDP. Construct one with
// NewWOLSender; the zero value is usable with Port=9 and 255.255.255.255.
type WOLSender struct {
	// Port defaults to 9 (the discard port, standard WOL).
	Port int
	// BroadcastTargets overrides the destination addresses. When empty the
	// sender uses 255.255.255.255 plus the interface directed broadcast.
	BroadcastTargets []string
	// Interface is used to bind the source address and to derive the directed
	// broadcast address. Optional.
	Interface *InterfaceInfo
}

// NewWOLSender returns a WOL sender that targets 255.255.255.255:9 and the
// interface's directed broadcast:9.
func NewWOLSender(info InterfaceInfo) *WOLSender {
	s := &WOLSender{Port: 9, BroadcastTargets: DefaultBroadcastTargets(info)}
	if info.Name != "" {
		cp := info
		s.Interface = &cp
	}
	return s
}

// DefaultBroadcastTargets returns the UDP destinations for WOL: the limited
// broadcast 255.255.255.255 plus the interface directed broadcast (if known).
func DefaultBroadcastTargets(info InterfaceInfo) []string {
	targets := []string{"255.255.255.255"}
	if info.Broadcast != "" && info.Broadcast != "255.255.255.255" {
		targets = append(targets, info.Broadcast)
	}
	return targets
}

// Wake sends a magic packet for mac to all configured broadcast targets.
// Returns the list of addresses actually sent to.
func (s *WOLSender) Wake(ctx context.Context, mac string) ([]string, error) {
	pkt, err := BuildMagicPacket(mac)
	if err != nil {
		return nil, err
	}
	port := s.Port
	if port <= 0 || port > 65535 {
		port = 9
	}
	targets := s.BroadcastTargets
	if len(targets) == 0 {
		targets = []string{"255.255.255.255"}
	}
	var d net.Dialer
	if s.Interface != nil && s.Interface.IP != "" {
		// Bind the source address so the packet leaves via the LAN interface.
		if ip := net.ParseIP(s.Interface.IP); ip != nil {
			d.LocalAddr = &net.UDPAddr{IP: ip}
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	var sent []string
	var errs []error
	for _, host := range targets {
		addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))
		conn, err := d.DialContext(ctx, "udp4", addr)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", addr, err))
			continue
		}
		_ = conn.SetWriteDeadline(deadline)
		if _, werr := conn.Write(pkt); werr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", addr, werr))
		} else {
			sent = append(sent, addr)
		}
		_ = conn.Close()
	}
	if len(sent) == 0 {
		if len(errs) == 0 {
			return nil, errors.New("scanner: WOL: no broadcast targets")
		}
		return nil, fmt.Errorf("scanner: WOL send failed: %w", errors.Join(errs...))
	}
	return sent, nil
}

// IsBroadcastAddr reports whether an address string looks like a limited
// broadcast target.
func IsBroadcastAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	host = strings.TrimSpace(host)
	ip := net.ParseIP(host).To4()
	if ip == nil {
		return false
	}
	return ip.Equal(net.IPv4bcast)
}
