package monitor

import (
	"context"
	"net/netip"
	"time"

	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// ProbeResult is the outcome of a single liveness probe against one host.
type ProbeResult struct {
	IP        string        `json:"ip"`
	Online    bool          `json:"online"`
	Method    string        `json:"method"`
	RTT       time.Duration `json:"rtt"`
	CheckedAt time.Time     `json:"checked_at"`
}

// probeLoop runs one liveness round every ProbeInterval until ctx is canceled,
// and also serves pending manual scan requests (scanCh).
func (s *Service) probeLoop(ctx context.Context) {
	// Run one round shortly after startup (after the initial scan has had a
	// chance to populate devices); then at the configured interval.
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			s.runProbeRound(ctx)
			next := time.Now().Add(s.opts.ProbeInterval)
			s.nextProbeMu.Lock()
			s.nextProbeAt = next
			s.nextProbeMu.Unlock()
			timer.Reset(s.opts.ProbeInterval)
		case <-s.scanCh:
			// Manual scan request: run it asynchronously so slow scans never
			// delay the probe tick. If a scan is already running, wait for it
			// to finish first.
			go func() {
				for {
					s.scanMu.Lock()
					running := s.scan.Running
					s.scanMu.Unlock()
					if !running {
						break
					}
					select {
					case <-ctx.Done():
						return
					case <-time.After(250 * time.Millisecond):
					}
				}
				if _, err := s.runScan(ctx, ScanTriggerManual); err != nil && ctx.Err() == nil {
					s.log.Debug("manual scan skipped", "err", err)
				}
			}()
			// Keep the timer running.
		}
	}
}

// runProbeRound performs one liveness round:
//  1. read the neighbor table; REACHABLE entries (and the gateway when it is
//     reachable) are positive evidence; STALE entries are "maybe".
//  2. for devices that are online but not confirmed this round, and whose
//     neighbor entry is missing/stale, send a single ICMP (then TCP fallback
//     when ICMP gets no reply). Online devices with a REACHABLE neighbor entry
//     are confirmed without any packet.
//  3. for devices currently offline, probe them too (a single packet) so a
//     returning device flips back online promptly.
//  4. apply the Tracker debounce and persist flips + events + SSE.
func (s *Service) runProbeRound(ctx context.Context) {
	start := time.Now()
	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		s.log.Warn("probe round: list devices failed", "err", err)
		return
	}
	entries, nerr := s.neighbor.Read(s.opts.Iface.Name)
	if nerr != nil {
		s.log.Debug("probe round: neighbor read failed", "err", nerr)
	}
	s.observeSecurityNeighbors(entries)

	byIP := map[string]scanner.NeighborEntry{}
	for _, e := range entries {
		if !e.Valid() {
			continue
		}
		byIP[e.IP] = e
	}

	// Keep tracker in sync with the DB and prune stale entries.
	keep := make(map[int64]bool, len(devices))
	for _, d := range devices {
		keep[d.ID] = true
		s.tracker.Sync(d.ID, d.Online, timeFromUnix(d.LastSeen))
	}
	s.tracker.Prune(keep)

	now := time.Now()
	var toProbe []scanner.Device
	confirmedViaNeighbor := map[int64]string{} // id -> reason

	for _, d := range devices {
		if d.IsTailnet() {
			// Tailnet devices are never ARP/ICMP probed: their online state is
			// maintained solely by the tailnet status sync (syncTailnet).
			continue
		}
		if d.IsSelf {
			// The LAN self row is the host itself: never ARP/ICMP probed (its
			// online state is maintained by the self sync).
			continue
		}
		if d.IP == "" {
			// No IP: cannot probe; a device with a MAC may still be online
			// but we cannot confirm it. Leave state as is.
			continue
		}
		e, hasEntry := byIP[d.IP]
		if hasEntry {
			// Entry MAC must match the device (avoid confirming the wrong
			// device after IP reuse).
			if e.MAC != d.MAC {
				toProbe = append(toProbe, d)
				continue
			}
			if e.State == "REACHABLE" || e.State == "PERMANENT" || e.State == "NOARP" {
				confirmedViaNeighbor[d.ID] = "neighbor:" + e.State
				continue
			}
			if e.State == "DELAY" || e.State == "PROBE" {
				s.tracker.Maybe(d.ID, now)
			}
		}
		// Not positively confirmed by the neighbor table: probe it.
		// - online devices get probed when the neighbor entry is stale/missing;
		// - offline devices get probed so returning devices are detected;
		// - devices seen very recently (last_seen within one interval) are
		//   only probed if offline or stale.
		toProbe = append(toProbe, d)
	}

	// Apply neighbor confirmation first.
	for _, d := range devices {
		reason, ok := confirmedViaNeighbor[d.ID]
		if !ok {
			continue
		}
		s.applyConfirm(ctx, d, reason, now)
	}

	// Skip devices currently being probed by the fast loop so the two loops
	// never send duplicate packets or race on the tracker.
	if len(toProbe) > 0 {
		filtered := toProbe[:0]
		for _, d := range toProbe {
			if s.tryBeginProbe(d.ID) {
				filtered = append(filtered, d)
			}
		}
		toProbe = filtered
	}

	// Probe the rest concurrently (bounded concurrency).
	results := make([]scanner.ProbeResult, len(toProbe))
	if len(toProbe) > 0 {
		sem := make(chan struct{}, 32)
		done := make(chan struct{}, len(toProbe))
		for i, d := range toProbe {
			if ctx.Err() != nil {
				break
			}
			sem <- struct{}{}
			go func(i int, d scanner.Device) {
				defer func() { <-sem; done <- struct{}{} }()
				pctx, cancel := context.WithTimeout(ctx, s.opts.ProbeTimeout*2)
				defer cancel()
				res, perr := s.multi.Probe(pctx, d.IP)
				if perr != nil {
					s.log.Debug("probe error", "ip", d.IP, "err", perr)
				}
				if !res.Online && ctx.Err() == nil && s.Capabilities().ARP.Available && s.ipInSubnet(d.IP) {
					// Last resort: single ARP packet (populates the neighbor
					// table; a reply proves the IP is alive at L2 even when
					// ICMP and TCP ports are blocked).
					actx, acancel := context.WithTimeout(ctx, 1200*time.Millisecond)
					obs, aerr := s.arp.Probe(actx, []string{d.IP}, 1000*time.Millisecond)
					acancel()
					if aerr == nil {
						for _, o := range obs {
							if o.IP == d.IP && (d.MAC == "" || normalizeMAC(o.MAC) == d.MAC) {
								res.Online = true
								res.Method = "arp"
							}
						}
					}
				}
				results[i] = res
			}(i, d)
		}
		// Wait for all in-flight probes (bounded by the probe timeout).
		for j := 0; j < len(toProbe); j++ {
			select {
			case <-done:
			case <-ctx.Done():
				j = len(toProbe) // stop waiting
			}
		}
	}

	// Apply probe results.
	for i, d := range toProbe {
		if ctx.Err() != nil {
			return
		}
		res := results[i]
		if res.Online {
			s.applyConfirm(ctx, d, res.Method, now)
			continue
		}
		if res.IP == "" {
			// Probe did not run (context canceled) — skip rather than count a
			// miss, to avoid cascading offline flips during shutdown.
			continue
		}
		flipped, reason := s.tracker.Miss(d.ID, now)
		if flipped {
			changed, updated, serr := s.opts.Store.SetOnline(ctx, d.ID, false, now.Unix())
			if serr != nil {
				s.log.Warn("mark device offline failed", "err", serr, "mac", d.MAC)
				continue
			}
			if changed {
				_, _ = s.opts.Store.AddDeviceEventAt(ctx, d.ID, "offline",
					"离线 · "+reason, "", now.Unix())
				s.broadcastDeviceEvent(updated, "offline")
				s.log.Info("device offline", "mac", d.MAC, "ip", d.IP, "reason", reason)
				// Online state is a primary-selection tie-breaker for merge
				// groups (random-only clusters); recompute off the lock the
				// probe round does not hold.
				s.ingestMu.Lock()
				if merr := s.recomputeMergesLocked(ctx); merr != nil {
					s.log.Warn("recompute device merges after offline failed", "err", merr)
				}
				s.ingestMu.Unlock()
			}
		}
	}

	s.rounds++
	s.lastRound = start
	s.log.Debug("probe round done", "devices", len(devices), "probed", len(toProbe),
		"neighbor_confirmed", len(confirmedViaNeighbor), "duration_ms", time.Since(start).Milliseconds())
}

// applyConfirm records positive evidence for a device, flipping offline ->
// online if needed, and updates last_seen.
func (s *Service) applyConfirm(ctx context.Context, d scanner.Device, method string, now time.Time) {
	if d.IP != "" && d.MAC != "" {
		s.observeSecurityIPMAC(d.IP, d.MAC, "probe")
	}
	s.tracker.Sync(d.ID, d.Online, timeFromUnix(d.LastSeen))
	flipped := s.tracker.Confirm(d.ID, now)
	if d.Online && !flipped {
		// Already online: ensure last_seen advances.
		_ = s.opts.Store.UpdateDeviceIdentity(ctx, d.ID, store.DeviceIdentity{SeenAt: now.Unix()})
		return
	}
	changed, updated, err := s.opts.Store.SetOnline(ctx, d.ID, true, now.Unix())
	if err != nil {
		s.log.Warn("mark device online failed", "err", err, "mac", d.MAC)
		return
	}
	if changed {
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, d.ID, "online",
			"上线 · "+d.IP+" · 来源 "+method, "", now.Unix())
		s.broadcastDeviceEvent(updated, "online")
		s.log.Info("device online", "mac", d.MAC, "ip", d.IP, "method", method)
		// Online state is a tie-breaker for ambiguous hostname matches.
		s.ingestMu.Lock()
		if lerr := s.recomputeLinksLocked(ctx); lerr != nil {
			s.log.Warn("recompute device links after online failed", "err", lerr)
		}
		if merr := s.recomputeMergesLocked(ctx); merr != nil {
			s.log.Warn("recompute device merges after online failed", "err", merr)
		}
		s.ingestMu.Unlock()
	}
}

func (s *Service) ipInSubnet(ipStr string) bool {
	ip, err := netip.ParseAddr(ipStr)
	if err != nil || !ip.Is4() {
		return false
	}
	prefix, perr := netip.ParsePrefix(s.opts.Iface.Subnet)
	if perr != nil {
		return false
	}
	return prefix.Contains(ip)
}
