//go:build linux

package scanner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

// PassiveSniffer listens for ARP frames on the LAN interface using an
// AF_PACKET socket and reports sender IP+MAC presence sightings. It is purely
// passive: it never sends packets.
//
// CPU cost: the socket is opened with the ARP protocol filter (ETH_P_ARP), so
// the kernel only copies ARP frames into our receive buffer; everything else
// (TCP/UDP/ICMP/broadcast storms) is discarded in the kernel. Userspace parses
// only the fixed 42-byte Ethernet+ARP header of each queued frame and drops
// non-ARP / malformed frames immediately; the monitor additionally rate-limits
// actions per device.
type PassiveSniffer struct {
	Iface InterfaceInfo
	// Logf receives debug/warning messages (nil = silent).
	Logf func(format string, args ...any)
}

// NewPassiveSniffer returns a passive ARP sniffer bound to the LAN interface.
func NewPassiveSniffer(info InterfaceInfo) *PassiveSniffer {
	return &PassiveSniffer{Iface: info}
}

func (s *PassiveSniffer) logf(format string, args ...any) {
	if s.Logf != nil {
		s.Logf(format, args...)
	}
}

// htons converts a host-order 16-bit value to network byte order (the form
// AF_PACKET expects for the protocol argument and sockaddr_ll.Protocol).
func htons(v uint16) uint16 {
	return v<<8 | v>>8
}

// Listen blocks until ctx is canceled, delivering filtered ARP presence
// sightings to onSighting. Socket errors reconnect with backoff (1s..30s).
// When the socket cannot be opened (missing CAP_NET_RAW), it logs once and
// returns; all other detection keeps working.
func (s *PassiveSniffer) Listen(ctx context.Context, onSighting func(PresenceSighting)) {
	if onSighting == nil {
		return
	}
	ifIndex := s.Iface.Index
	if ifIndex == 0 && s.Iface.Name != "" {
		if ifi, err := net.InterfaceByName(s.Iface.Name); err == nil {
			ifIndex = ifi.Index
		}
	}
	if ifIndex == 0 {
		s.logf("passive ARP sniff skipped: interface %q not found", s.Iface.Name)
		return
	}
	subnet, selfIP, selfMAC := s.Iface.Subnet, s.Iface.IP, s.Iface.MAC
	backoff := time.Second
	const maxBackoff = 30 * time.Second
	loggedUnavailable := false
	for ctx.Err() == nil {
		start := time.Now()
		err := s.listenOnce(ctx, ifIndex, subnet, selfIP, selfMAC, onSighting)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if errors.Is(err, ErrCapabilityUnavailable) {
				if !loggedUnavailable {
					s.logf("passive ARP sniff unavailable (degraded silently): %v", err)
					loggedUnavailable = true
				}
			} else {
				s.logf("passive ARP sniff error, reconnecting in %s: %v", backoff, err)
			}
		}
		if time.Since(start) > 5*time.Second {
			backoff = time.Second
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}

func (s *PassiveSniffer) listenOnce(ctx context.Context, ifIndex int, subnet, selfIP, selfMAC string, onSighting func(PresenceSighting)) error {
	fd, err := unix.Socket(unix.AF_PACKET, unix.SOCK_RAW|unix.SOCK_CLOEXEC, int(htons(etherTypeARP)))
	if err != nil {
		if errors.Is(err, unix.EPERM) || errors.Is(err, unix.EACCES) {
			return fmt.Errorf("%w: AF_PACKET socket: %v", ErrCapabilityUnavailable, err)
		}
		return fmt.Errorf("AF_PACKET socket: %w", err)
	}
	defer unix.Close(fd)
	// Kernel-side protocol filter: only ARP frames are queued. Best effort:
	// ignore failure (socket protocol already restricts to ARP).
	_ = unix.SetsockoptInt(fd, unix.SOL_PACKET, unix.PACKET_IGNORE_OUTGOING, 1)
	if err := unix.Bind(fd, &unix.SockaddrLinklayer{
		Protocol: htons(etherTypeARP),
		Ifindex:  ifIndex,
	}); err != nil {
		return fmt.Errorf("AF_PACKET bind ifindex %d: %w", ifIndex, err)
	}
	tv := unix.NsecToTimeval(int64(500 * time.Millisecond))
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv); err != nil {
		return fmt.Errorf("AF_PACKET SO_RCVTIMEO: %w", err)
	}
	buf := make([]byte, 2048)
	for {
		if ctx.Err() != nil {
			return nil
		}
		n, _, rerr := unix.Recvfrom(fd, buf, 0)
		if rerr != nil {
			if errors.Is(rerr, unix.EINTR) || errors.Is(rerr, unix.EAGAIN) || errors.Is(rerr, unix.EWOULDBLOCK) {
				continue
			}
			if errors.Is(rerr, unix.ENETDOWN) {
				return fmt.Errorf("interface down: %w", rerr)
			}
			return rerr
		}
		if n < etherHeaderLen+arpPacketLen {
			continue
		}
		pkt, ok := ParseARPFrame(buf[:n])
		if !ok {
			continue
		}
		sight, ok := ARPPresenceFilter(pkt, subnet, selfIP, selfMAC)
		if !ok {
			continue
		}
		onSighting(sight)
	}
}
