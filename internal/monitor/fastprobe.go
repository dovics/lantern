package monitor

import (
	"context"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// fastProbeConcurrency bounds the number of concurrently probed devices in a
// fast probe tick.
const fastProbeConcurrency = 8

// fastProbeLoop probes devices that went offline within
// Options.RecentOfflineWindow every Options.FastProbeInterval, so a returning
// device is detected within a few seconds instead of waiting up to one base
// ProbeInterval (45s). It stops when ctx is canceled.
//
// The base probe loop (probeLoop) remains the only owner of offline detection
// and miss counting: a failed fast probe never counts as a miss and never
// flips a device offline. Only positive evidence is applied, through the same
// applyConfirm path as the base loop.
func (s *Service) fastProbeLoop(ctx context.Context) {
	interval := s.opts.FastProbeInterval
	window := s.opts.RecentOfflineWindow
	if interval <= 0 || window <= 0 {
		return
	}
	// Wait for the startup scan/baseline so the first fast tick does not race
	// startup discovery.
	select {
	case <-ctx.Done():
		return
	case <-s.startupDone:
	}
	s.log.Info("fast probe enabled", "interval", interval.String(), "recent_offline_window", window.String())
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.runFastProbeTick(ctx)
		}
	}
}

// fastProbeCandidate is a device eligible for a fast probe tick.
type fastProbeCandidate struct {
	device       scanner.Device
	offlineSince time.Time
	hintOnly     bool
}

// selectFastProbeCandidates returns the offline LAN devices whose most recent
// offline transition is within window (or that carry a recent offline-ish
// neighbor hint), excluding tailnet/self rows and devices without an IP. It is
// pure so it can be unit tested deterministically.
func selectFastProbeCandidates(devices []scanner.Device, offlineSince map[int64]int64, hints map[string]time.Time, window time.Duration, now time.Time, hasIP func(string) bool) []fastProbeCandidate {
	if window <= 0 {
		return nil
	}
	cutoff := now.Add(-window)
	var out []fastProbeCandidate
	for _, d := range devices {
		if d.IsTailnet() || d.IsSelf {
			continue
		}
		if d.IP == "" || (hasIP != nil && !hasIP(d.IP)) {
			continue
		}
		if d.Online {
			continue
		}
		since := time.Time{}
		if ts := offlineSince[d.ID]; ts > 0 {
			since = time.Unix(ts, 0)
		}
		hint := recentHint(hints, d, cutoff)
		if since.IsZero() && hint.IsZero() {
			continue
		}
		if !since.IsZero() && since.Before(cutoff) && hint.IsZero() {
			// Went offline longer ago than the window and no fresh hint.
			continue
		}
		out = append(out, fastProbeCandidate{device: d, offlineSince: since, hintOnly: since.IsZero()})
	}
	return out
}

// recentHint returns the newest hint timestamp for the device's IP or MAC
// that is newer than cutoff (zero when none).
func recentHint(hints map[string]time.Time, d scanner.Device, cutoff time.Time) time.Time {
	var best time.Time
	consider := func(t time.Time) {
		if t.After(cutoff) && t.After(best) {
			best = t
		}
	}
	if d.IP != "" {
		if t, ok := hints["ip:"+d.IP]; ok {
			consider(t)
		}
	}
	if m := normalizeMAC(d.MAC); m != "" {
		if t, ok := hints["mac:"+m]; ok {
			consider(t)
		}
	}
	return best
}

// runFastProbeTick performs one fast probe pass over recently offline devices.
func (s *Service) runFastProbeTick(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		s.log.Debug("fast probe: list devices failed", "err", err)
		return
	}
	now := time.Now()
	offlineSince := map[int64]int64{}
	if since, oerr := s.opts.Store.OfflineSinceByDevice(ctx); oerr == nil {
		offlineSince = since
	} else {
		s.log.Debug("fast probe: offline since query failed", "err", oerr)
	}
	hints := s.snapshotHints()
	candidates := selectFastProbeCandidates(devices, offlineSince, hints, s.opts.RecentOfflineWindow, now, s.ipInSubnet)
	if len(candidates) == 0 {
		return
	}
	sem := make(chan struct{}, fastProbeConcurrency)
	var wg sync.WaitGroup
	for _, c := range candidates {
		if ctx.Err() != nil {
			break
		}
		d := c.device
		if !s.tryBeginProbe(d.ID) {
			continue // already being probed by the base loop or another tick
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			defer s.endProbe(d.ID)
			pctx, cancel := context.WithTimeout(ctx, s.opts.ProbeTimeout*2)
			res := s.probeDeviceForFast(pctx, d)
			cancel()
			if ctx.Err() != nil {
				return
			}
			if res.Online {
				// Positive evidence only: never Miss()/offline on failure.
				s.applyConfirm(ctx, d, res.Method, time.Now())
				s.log.Debug("fast probe found device online", "mac", d.MAC, "ip", d.IP, "method", res.Method)
			}
		}()
	}
	wg.Wait()
}

// fastProbe calls the single-device probe function (tests may override
// fastProbeFn; the default uses MultiProber with an ARP fallback, the same
// evidence sources as the base probe round).
func (s *Service) probeDeviceForFast(ctx context.Context, d scanner.Device) scanner.ProbeResult {
	if s.fastProbeFn != nil {
		return s.fastProbeFn(ctx, d)
	}
	res, perr := s.multi.Probe(ctx, d.IP)
	if perr != nil {
		s.log.Debug("fast probe error", "ip", d.IP, "err", perr)
	}
	if !res.Online && ctx.Err() == nil && s.Capabilities().ARP.Available && s.ipInSubnet(d.IP) {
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
	if res.IP == "" {
		res.IP = d.IP
	}
	return res
}

// tryBeginProbe marks a device as having an in-flight probe (base or fast
// loop). It returns false when a probe for the device is already running.
func (s *Service) tryBeginProbe(id int64) bool {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	if s.inflight == nil {
		s.inflight = map[int64]bool{}
	}
	if s.inflight[id] {
		return false
	}
	s.inflight[id] = true
	return true
}

func (s *Service) endProbe(id int64) {
	s.inflightMu.Lock()
	delete(s.inflight, id)
	s.inflightMu.Unlock()
}

// snapshotHints returns a copy of the offline-hint keys (pruning entries older
// than the recent-offline window).
func (s *Service) snapshotHints() map[string]time.Time {
	window := s.opts.RecentOfflineWindow
	if window <= 0 {
		window = 5 * time.Minute
	}
	cutoff := time.Now().Add(-window)
	s.hintMu.Lock()
	defer s.hintMu.Unlock()
	out := make(map[string]time.Time, len(s.hintKeys))
	for k, t := range s.hintKeys {
		if t.After(cutoff) {
			out[k] = t
		} else {
			delete(s.hintKeys, k)
		}
	}
	return out
}

// fastProbeStatus returns the fast-probe fields for ScanStatus.
func (s *Service) fastProbeStatus() (intervalSec, windowSec int64, enabled bool) {
	if s.opts.FastProbeInterval <= 0 || s.opts.RecentOfflineWindow <= 0 {
		return 0, 0, false
	}
	return int64(s.opts.FastProbeInterval / time.Second), int64(s.opts.RecentOfflineWindow / time.Second), true
}
