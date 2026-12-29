package monitor

import (
	"context"
	"errors"
	"time"
)

// periodicScanLoop runs a full discovery scan (the same runScan path as a
// manual POST /api/scan) every Options.ScanInterval, starting one interval
// after the startup scan and its baseline hold have finished. It stops when
// ctx is canceled.
//
// A tick that arrives while another scan is already running (manual or
// startup) is skipped and logged rather than queued, so periodic scans never
// pile up duplicates.
func (s *Service) periodicScanLoop(ctx context.Context) {
	interval := s.opts.ScanInterval
	if interval <= 0 {
		return
	}
	// Wait for the startup scan/baseline before starting the ticker so the
	// first periodic scan is one full interval after startup work finishes.
	select {
	case <-ctx.Done():
		return
	case <-s.startupDone:
	}
	s.log.Info("periodic discovery scan enabled", "interval", interval.String())
	s.setNextScanAt(time.Now().Add(interval))

	timer := time.NewTimer(interval)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			s.setNextScanAt(time.Time{})
			return
		case <-timer.C:
			// Reserve the following slot before running so /api/scan/status
			// always reports the next scheduled time, even during the scan.
			s.setNextScanAt(time.Now().Add(interval))
			s.runScheduledScan(ctx)
			timer.Reset(interval)
		}
	}
}

// runScheduledScan runs one periodic discovery scan if no other scan is in
// progress, logging the start, finish or skip.
func (s *Service) runScheduledScan(ctx context.Context) {
	if ctx.Err() != nil {
		return
	}
	s.scanMu.Lock()
	running := s.scan.Running
	s.scanMu.Unlock()
	if running {
		s.log.Info("periodic scan skipped: another scan is running", "next_in", s.opts.ScanInterval.String())
		return
	}
	start := time.Now()
	s.log.Info("periodic scan starting", "trigger", ScanTriggerScheduled)
	res, err := s.scanFn(ctx, ScanTriggerScheduled)
	if err != nil {
		if errors.Is(err, ErrScanRunning) {
			s.log.Info("periodic scan skipped: another scan is running", "next_in", s.opts.ScanInterval.String())
			return
		}
		if ctx.Err() == nil {
			s.log.Warn("periodic scan failed", "err", err)
		}
		return
	}
	if ctx.Err() != nil {
		return
	}
	s.log.Info("periodic scan complete", "found", res.Found, "new", res.New, "known", res.Known,
		"duration_ms", time.Since(start).Milliseconds())
}

// setNextScanAt records the next scheduled scan time for ScanStatus. Zero
// clears it.
func (s *Service) setNextScanAt(t time.Time) {
	s.nextScanMu.Lock()
	s.nextScanAt = t
	s.nextScanMu.Unlock()
}
