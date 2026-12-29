package monitor

import (
	"context"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// realtimeEvidence is one positive presence observation from a passive
// real-time source (netlink neighbor event or AF_PACKET ARP sniff).
type realtimeEvidence struct {
	IP     string
	MAC    string
	Source string // "neighbor-event" | "arp-sniff"
	Method string // e.g. "neighbor:REACHABLE", "arp-sniff"
	At     time.Time
}

// realtimeQueueSize bounds the evidence queue so a traffic burst can never
// block a watcher goroutine; excess evidence is dropped (rate limits already
// collapse repeated sightings).
const realtimeQueueSize = 256

// startRealtime launches the passive real-time detection goroutines:
//   - netlink RTM_NEWNEIGH / RTM_DELNEIGH subscription on the LAN interface;
//   - AF_PACKET ARP sniffer on the LAN interface;
//   - a single processor that turns evidence into confirm/ingest actions.
//
// Each source degrades silently (logs once) if its socket is unavailable.
func (s *Service) startRealtime(ctx context.Context) {
	watch := scanner.NewNeighborWatcher(s.opts.Iface)
	watch.Logf = func(format string, args ...any) { s.log.Debug("neighbor watch: "+format, args...) }
	sniff := scanner.NewPassiveSniffer(s.opts.Iface)
	sniff.Logf = func(format string, args ...any) { s.log.Debug("arp sniff: "+format, args...) }

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		watch.Watch(ctx, func(ev scanner.NeighborEvent) {
			s.onNeighborEvent(ctx, ev)
		})
	}()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		sniff.Listen(ctx, func(sit scanner.PresenceSighting) {
			s.onARPPresence(ctx, sit)
		})
	}()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.realtimeLoop(ctx)
	}()
}

// realtimeLoop consumes the evidence queue until ctx is canceled. It is the
// only goroutine touching device state from passive real-time sources, so
// watcher callbacks never block on the store.
func (s *Service) realtimeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-s.realtimeCh:
			// Use a short per-evidence timeout so store errors cannot wedge
			// the loop; background ctx cancellation still ends it.
			ectx, cancel := context.WithTimeout(ctx, 5*time.Second)
			s.handleRealtimeEvidence(ectx, ev)
			cancel()
		}
	}
}

// queueEvidence enqueues evidence without blocking. It returns false when the
// queue is full and the evidence was dropped.
func (s *Service) queueEvidence(ev realtimeEvidence) bool {
	select {
	case s.realtimeCh <- ev:
		return true
	default:
		return false
	}
}

// onNeighborEvent handles one filtered netlink neighbor event. Positive
// states (REACHABLE/PERMANENT/NOARP) with a unicast MAC become presence
// evidence; DELNEIGH/FAILED/INCOMPLETE only leave an offline hint for the
// fast probe scheduler and never flip anything offline.
func (s *Service) onNeighborEvent(ctx context.Context, ev scanner.NeighborEvent) {
	if scanner.NeighborEventPositive(ev.State) && ev.MAC != "" {
		if !s.neighLimiter.Allow(ev.MAC) {
			return
		}
		s.queueEvidence(realtimeEvidence{
			IP: ev.IP, MAC: ev.MAC, Source: "neighbor-event",
			Method: "neighbor:" + ev.State, At: time.Now(),
		})
		return
	}
	if scanner.NeighborEventOfflineHint(ev.Kind, ev.State) {
		s.noteOfflineHint(ev.IP, ev.MAC)
	}
}

// onARPPresence handles one passive ARP sighting (sender of an ARP request or
// reply). Rate-limited per IP+MAC so a chatty host cannot amplify DB writes.
func (s *Service) onARPPresence(ctx context.Context, sit scanner.PresenceSighting) {
	if sit.IP == "" || sit.MAC == "" {
		return
	}
	if !s.sniffLimiter.Allow(sit.IP + "|" + sit.MAC) {
		return
	}
	s.queueEvidence(realtimeEvidence{
		IP: sit.IP, MAC: sit.MAC, Source: sit.Source, Method: sit.Source, At: time.Now(),
	})
}

// noteOfflineHint records a weak "peer may be gone" hint (DELNEIGH / FAILED /
// INCOMPLETE) that only makes the device eligible for fast probing. It never
// changes online state.
func (s *Service) noteOfflineHint(ip, mac string) {
	now := time.Now()
	s.hintMu.Lock()
	defer s.hintMu.Unlock()
	if s.hintKeys == nil {
		s.hintKeys = map[string]time.Time{}
	}
	if ip != "" {
		s.hintKeys["ip:"+ip] = now
	}
	if mac != "" {
		s.hintKeys["mac:"+strings.ToLower(mac)] = now
	}
}

// handleRealtimeEvidence applies positive presence evidence: a known device
// goes through the same confirm path as a probe hit (Tracker.Confirm ->
// SetOnline(true) + online event + SSE only when it was offline; already
// online devices only advance last_seen without SSE spam). An unknown device
// goes through the normal ingest path so ARP traffic can discover new devices
// (new_device alert + event, subject to the startup baseline).
func (s *Service) handleRealtimeEvidence(ctx context.Context, ev realtimeEvidence) {
	ip := strings.TrimSpace(ev.IP)
	mac := normalizeMAC(ev.MAC)
	if ip == "" || mac == "" {
		return
	}
	if scanner.IsZeroMAC(mac) || scanner.IsBroadcastMAC(mac) || scanner.IsMulticastMAC(mac) {
		return
	}
	if !s.ipInSubnet(ip) {
		return
	}
	if ip == s.opts.Iface.IP && mac == normalizeMAC(s.opts.Iface.MAC) {
		return
	}
	now := ev.At
	if now.IsZero() {
		now = time.Now()
	}
	s.observeSecurityIPMAC(ip, mac, ev.Source)

	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		s.log.Debug("realtime: list devices failed", "err", err)
		return
	}
	var byMAC *scanner.Device
	var byIP *scanner.Device
	var ipConflictWith *scanner.Device
	for i := range devices {
		d := &devices[i]
		if d.IsTailnet() || d.IsSelf {
			continue
		}
		if normalizeMAC(d.MAC) == mac {
			byMAC = d
		}
		if d.IP == ip {
			byIP = d
			if normalizeMAC(d.MAC) != mac {
				ipConflictWith = d
			}
		}
	}

	if byMAC != nil {
		d := *byMAC
		if d.IP == "" || d.IP == ip {
			// Same identity: use the exact probe-loop confirm path.
			s.applyConfirm(ctx, d, ev.Method, now)
			return
		}
		// Known MAC with a new IP (DHCP move): the ingest path records the IP
		// change and confirms online in one step.
		obs := scanner.Observation{MAC: mac, IP: ip, Confirmed: true, Source: ev.Source,
			IsGateway: ip == s.opts.Iface.Gateway}
		if ierr := s.ingest(ctx, obs, &scanResult{}, nil); ierr != nil {
			s.log.Debug("realtime: ingest ip change failed", "err", ierr, "mac", mac)
		}
		return
	}
	if byIP != nil && ipConflictWith != nil {
		// A different MAC claims an IP owned by a known device: never confirm
		// the wrong device and never create a conflicting row; the security
		// observer above already recorded the observation.
		s.log.Debug("realtime: ip/mac mismatch ignored", "ip", ip, "mac", mac,
			"known_mac", ipConflictWith.MAC)
		return
	}
	// Unknown device: passive discovery through the standard ingest path.
	obs := scanner.Observation{MAC: mac, IP: ip, Confirmed: true, Source: ev.Source,
		IsGateway: ip == s.opts.Iface.Gateway}
	if ierr := s.ingest(ctx, obs, &scanResult{}, nil); ierr != nil {
		s.log.Debug("realtime: ingest new sighting failed", "err", ierr, "mac", mac)
	}
}
