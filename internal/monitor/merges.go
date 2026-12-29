package monitor

import (
	"context"
	"time"

	"github.com/dovics/lantern/internal/merge"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// RecomputeMerges recomputes the automatic duplicate-LAN-device merge groups
// and persists them, broadcasting SSE device events (reason "merge_change")
// for every changed device. It is safe to call from the API layer (manual
// override handlers). Lock order matches RecomputeLinks: tailnetSyncMu before
// ingestMu (the internal recomputeMergesLocked is called directly by paths
// that already hold ingestMu).
func (s *Service) RecomputeMerges(ctx context.Context) error {
	s.tailnetSyncMu.Lock()
	defer s.tailnetSyncMu.Unlock()
	s.ingestMu.Lock()
	defer s.ingestMu.Unlock()
	return s.recomputeMergesLocked(ctx)
}

// recomputeMergesLocked is the body of RecomputeMerges. The caller holds
// ingestMu (and normally tailnetSyncMu).
func (s *Service) recomputeMergesLocked(ctx context.Context) error {
	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		return err
	}
	existing, err := s.opts.Store.ListDeviceMerges(ctx)
	if err != nil {
		return err
	}
	exists := make(map[int64]bool, len(devices))
	selfIDs := make(map[int64]bool)
	var manual []merge.ManualMerge
	var blocked []merge.BlockedPair
	planInput := make([]merge.Device, 0, len(devices))
	for _, d := range devices {
		exists[d.ID] = true
		if d.IsSelf {
			selfIDs[d.ID] = true
		}
		if d.Network == scanner.NetworkLAN {
			planInput = append(planInput, merge.Device{
				ID: d.ID, Network: d.Network, IP: d.IP, MAC: d.MAC,
				Hostname: d.Hostname, Name: d.Name, Vendor: d.Vendor, Model: d.Model,
				Services: d.Services, Online: d.Online, IsGateway: d.IsGateway, IsSelf: d.IsSelf,
				FirstSeen: d.FirstSeen, LastSeen: d.LastSeen,
			})
		}
	}
	desired := make([]store.DeviceMerge, 0, len(devices))
	manualMerged := map[int64]bool{}
	manualPair := map[[2]int64]bool{}
	for _, m := range existing {
		if selfIDs[m.PrimaryDeviceID] || selfIDs[m.MergedDeviceID] {
			continue // self rows never participate in merges
		}
		if m.ManualBlocked {
			blocked = append(blocked, merge.BlockedPair{DeviceA: m.PrimaryDeviceID, DeviceB: m.MergedDeviceID})
			continue
		}
		if m.Source != scanner.MergeSourceManual {
			continue
		}
		// Preserve manual merges verbatim (ReplaceDeviceMerges keeps their id
		// and created_at when unchanged); drop stale rows whose endpoint
		// vanished.
		if exists[m.PrimaryDeviceID] && exists[m.MergedDeviceID] {
			manual = append(manual, merge.ManualMerge{PrimaryDeviceID: m.PrimaryDeviceID, MergedDeviceID: m.MergedDeviceID})
			manualMerged[m.MergedDeviceID] = true
			manualPair[[2]int64{m.PrimaryDeviceID, m.MergedDeviceID}] = true
			desired = append(desired, m)
		}
	}
	plan := merge.Compute(planInput, manual, blocked)
	for _, m := range plan.Merges {
		if manualMerged[m.MergedDeviceID] || manualPair[[2]int64{m.PrimaryDeviceID, m.MergedDeviceID}] {
			continue // never downgrade a manual merge to an automatic one
		}
		desired = append(desired, store.DeviceMerge{
			PrimaryDeviceID: m.PrimaryDeviceID,
			MergedDeviceID:  m.MergedDeviceID,
			Source:          m.Source,
			Confidence:      m.Confidence,
			Reason:          m.Reason,
		})
	}
	changes, err := s.opts.Store.ReplaceDeviceMerges(ctx, desired, time.Now().Unix())
	if err != nil {
		return err
	}
	if changes.Empty() {
		return nil
	}
	for _, id := range changes.DeviceIDs() {
		if d, gerr := s.opts.Store.GetDevice(ctx, id); gerr == nil {
			s.broadcastDeviceEvent(d, "merge_change")
		}
	}
	return nil
}
