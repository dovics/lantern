package monitor

import (
	"context"
	"time"

	"github.com/dovics/lantern/internal/links"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// RecomputeLinks recomputes the automatic LAN <-> Tailnet associations and
// persists them, broadcasting SSE device events for every changed device.
// It is safe to call from the API layer (manual override handlers). Lock
// order matches syncTailnet: tailnetSyncMu before ingestMu (an independent
// call takes both in that order; the internal recomputeLinksLocked is called
// directly from syncTailnet, which already holds both).
func (s *Service) RecomputeLinks(ctx context.Context) error {
	s.tailnetSyncMu.Lock()
	defer s.tailnetSyncMu.Unlock()
	s.ingestMu.Lock()
	defer s.ingestMu.Unlock()
	return s.recomputeLinksLocked(ctx)
}

// recomputeLinksLocked is the body of RecomputeLinks. The caller holds
// ingestMu (and normally tailnetSyncMu).
func (s *Service) recomputeLinksLocked(ctx context.Context) error {
	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		return err
	}
	existing, err := s.opts.Store.ListDeviceLinks(ctx)
	if err != nil {
		return err
	}
	exists := make(map[int64]bool, len(devices))
	selfIDs := make(map[int64]bool)
	manualSet := map[[2]int64]bool{}
	var manual []links.ManualLink
	var blocked []links.BlockedPair
	planInput := make([]links.Device, 0, len(devices))
	for _, d := range devices {
		exists[d.ID] = true
		if d.IsSelf {
			selfIDs[d.ID] = true
		}
		planInput = append(planInput, links.Device{
			ID: d.ID, Network: d.Network, IP: d.IP, MAC: d.MAC,
			Hostname: d.Hostname, TailnetDNSName: d.TailnetDNSName, CurAddr: d.CurAddr,
			Online: d.Online, IsGateway: d.IsGateway, IsSelf: d.IsSelf, LastSeen: d.LastSeen,
		})
	}
	desired := make([]store.DeviceLink, 0, len(devices))
	for _, l := range existing {
		// The self pair is forced (source "self"): ignore any stale manual
		// link/block rows that reference a self device (they cannot be
		// created through the API anymore).
		if selfIDs[l.LanDeviceID] || selfIDs[l.TailnetDeviceID] {
			continue
		}
		if l.ManualBlocked {
			blocked = append(blocked, links.BlockedPair{LanDeviceID: l.LanDeviceID, TailnetDeviceID: l.TailnetDeviceID})
			continue
		}
		if l.Source != scanner.LinkSourceManual {
			continue
		}
		// Preserve manual links verbatim (ReplaceDeviceLinks keeps their id
		// and created_at when the row is unchanged); drop stale rows whose
		// endpoint vanished.
		if exists[l.LanDeviceID] && exists[l.TailnetDeviceID] {
			manual = append(manual, links.ManualLink{LanDeviceID: l.LanDeviceID, TailnetDeviceID: l.TailnetDeviceID})
			manualSet[[2]int64{l.LanDeviceID, l.TailnetDeviceID}] = true
			desired = append(desired, l)
		}
	}
	plan := links.Compute(planInput, manual, blocked)
	for _, m := range plan.Matches {
		if manualSet[[2]int64{m.LanDeviceID, m.TailnetDeviceID}] {
			continue // never downgrade a manual link to an automatic one
		}
		desired = append(desired, store.DeviceLink{
			LanDeviceID: m.LanDeviceID, TailnetDeviceID: m.TailnetDeviceID,
			Source: m.Source, Confidence: m.Confidence, Reason: m.Reason,
		})
	}
	changes, err := s.opts.Store.ReplaceDeviceLinks(ctx, desired, time.Now().Unix())
	if err != nil {
		return err
	}
	if changes.Empty() {
		return nil
	}
	for _, id := range changes.DeviceIDs() {
		if d, gerr := s.opts.Store.GetDevice(ctx, id); gerr == nil {
			s.broadcastDeviceEvent(d, "link_change")
		}
	}
	return nil
}
