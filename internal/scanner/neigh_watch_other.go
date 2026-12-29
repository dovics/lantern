//go:build !linux

package scanner

import "context"

// NeighborWatcher is a no-op stub on non-Linux platforms: netlink neighbor
// event subscriptions are Linux-only; the neighbor table poll keeps working.
type NeighborWatcher struct {
	Iface InterfaceInfo
	Logf  func(format string, args ...any)
}

// NewNeighborWatcher returns a watcher stub.
func NewNeighborWatcher(info InterfaceInfo) *NeighborWatcher {
	return &NeighborWatcher{Iface: info}
}

// Watch returns immediately on non-Linux platforms.
func (w *NeighborWatcher) Watch(ctx context.Context, onEvent func(NeighborEvent)) {}

// PassiveSniffer is a no-op stub on non-Linux platforms (AF_PACKET is
// Linux-only).
type PassiveSniffer struct {
	Iface InterfaceInfo
	Logf  func(format string, args ...any)
}

// NewPassiveSniffer returns a sniffer stub.
func NewPassiveSniffer(info InterfaceInfo) *PassiveSniffer {
	return &PassiveSniffer{Iface: info}
}

// Listen returns immediately on non-Linux platforms.
func (s *PassiveSniffer) Listen(ctx context.Context, onSighting func(PresenceSighting)) {}
