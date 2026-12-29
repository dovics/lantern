package scanner

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"golang.org/x/sys/unix"
)

// NeighborWatcher subscribes to NETLINK_ROUTE for RTM_NEWNEIGH / RTM_DELNEIGH
// events on the LAN interface and reports filtered neighbor events as they
// happen. Reading the netlink neighbor multicast group needs no special
// privilege (no CAP_NET_RAW required); when the kernel or sandbox refuses the
// socket, Watch logs once and returns, leaving all other detection working.
type NeighborWatcher struct {
	Iface InterfaceInfo
	// Logf receives debug/warning messages (nil = silent).
	Logf func(format string, args ...any)
}

// NewNeighborWatcher returns a watcher bound to the LAN interface described by
// info.
func NewNeighborWatcher(info InterfaceInfo) *NeighborWatcher {
	return &NeighborWatcher{Iface: info}
}

func (w *NeighborWatcher) logf(format string, args ...any) {
	if w.Logf != nil {
		w.Logf(format, args...)
	}
}

// Watch blocks until ctx is canceled, delivering filtered neighbor events to
// onEvent. Socket errors trigger a reconnect with exponential backoff
// (1s..30s). It never panics on malformed kernel data.
func (w *NeighborWatcher) Watch(ctx context.Context, onEvent func(NeighborEvent)) {
	if onEvent == nil {
		return
	}
	ifIndex := w.Iface.Index
	if ifIndex == 0 && w.Iface.Name != "" {
		if ifi, err := net.InterfaceByName(w.Iface.Name); err == nil {
			ifIndex = ifi.Index
		}
	}
	if ifIndex == 0 {
		w.logf("neighbor event watch skipped: interface %q not found", w.Iface.Name)
		return
	}
	subnet := w.Iface.Subnet
	backoff := time.Second
	const maxBackoff = 30 * time.Second
	loggedUnavailable := false
	for ctx.Err() == nil {
		start := time.Now()
		err := w.watchOnce(ctx, ifIndex, subnet, onEvent)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			if errors.Is(err, ErrCapabilityUnavailable) {
				if !loggedUnavailable {
					w.logf("neighbor event watch unavailable (degraded silently): %v", err)
					loggedUnavailable = true
				}
			} else {
				w.logf("neighbor event watch error, reconnecting in %s: %v", backoff, err)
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

func (w *NeighborWatcher) watchOnce(ctx context.Context, ifIndex int, subnet string, onEvent func(NeighborEvent)) error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_ROUTE)
	if err != nil {
		return fmt.Errorf("%w: netlink socket: %v", ErrCapabilityUnavailable, err)
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return fmt.Errorf("%w: netlink bind: %v", ErrCapabilityUnavailable, err)
	}
	if err := unix.SetsockoptInt(fd, unix.SOL_NETLINK, unix.NETLINK_ADD_MEMBERSHIP, unix.RTNLGRP_NEIGH); err != nil {
		return fmt.Errorf("%w: netlink RTNLGRP_NEIGH membership: %v", ErrCapabilityUnavailable, err)
	}
	tv := unix.NsecToTimeval(int64(500 * time.Millisecond))
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &tv); err != nil {
		return fmt.Errorf("netlink SO_RCVTIMEO: %w", err)
	}
	buf := make([]byte, 32*1024)
	for {
		if ctx.Err() != nil {
			return nil
		}
		n, _, rerr := unix.Recvfrom(fd, buf, 0)
		if rerr != nil {
			if errors.Is(rerr, unix.EINTR) || errors.Is(rerr, unix.EAGAIN) || errors.Is(rerr, unix.EWOULDBLOCK) {
				continue
			}
			if errors.Is(rerr, unix.ENOBUFS) {
				// Socket buffer overrun: events were lost, keep reading.
				continue
			}
			return rerr
		}
		for _, ev := range ParseNetlinkNeighborMessages(buf[:n]) {
			ev, ok := FilterNeighborEvent(ev, ifIndex, subnet)
			if !ok {
				continue
			}
			onEvent(ev)
		}
	}
}
