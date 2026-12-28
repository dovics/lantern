package monitor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
)

// defaultSelfRefresh is how often the LAN self row ("本机") is reconciled
// while LANtern runs (picks up DHCP IP changes and re-creates a missing row).
const defaultSelfRefresh = 30 * time.Second

// Self row constants (see docs/self-device-notes.md).
const (
	selfDeviceName    = "本机"
	selfLANVendor     = "LANtern 本机"
	selfLANTypeReason = "LANtern 运行所在主机"
)

// selfRefreshInterval returns the configured self sync period.
func (s *Service) selfRefreshInterval() time.Duration {
	if s.opts.SelfRefresh > 0 {
		return s.opts.SelfRefresh
	}
	return defaultSelfRefresh
}

// selfLoop periodically reconciles the LAN self row until ctx is canceled.
// It runs independently of Tailscale: the LAN self row exists even when
// Tailscale is disabled (LANTERN_TAILSCALE=off) or unreachable.
func (s *Service) selfLoop(ctx context.Context) {
	ticker := time.NewTicker(s.selfRefreshInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.SyncSelf(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("self device sync failed", "err", err)
			}
		}
	}
}

// SyncSelf reconciles the LAN self row ("本机") and its forced link to the
// Tailscale Self row. It is safe to call from the API layer / tests. Lock
// order matches syncTailnet: tailnetSyncMu before ingestMu.
func (s *Service) SyncSelf(ctx context.Context) error {
	s.tailnetSyncMu.Lock()
	defer s.tailnetSyncMu.Unlock()
	s.ingestMu.Lock()
	defer s.ingestMu.Unlock()
	return s.syncSelfLANLocked(ctx, time.Now())
}

// selfLANIdentity returns the current LAN interface IP and normalized MAC for
// the self row. It re-reads the interface when possible so a DHCP address
// change is reflected without a restart; in tests / when detection fails the
// configured Options.Iface values are used.
func (s *Service) selfLANIdentity() (ip, mac string) {
	iface := s.opts.Iface
	ip, mac = iface.IP, iface.MAC
	if strings.TrimSpace(iface.Name) != "" {
		if info, err := scanner.DetectInterface(iface.Name, iface.Subnet); err == nil {
			if info.IP != "" {
				ip = info.IP
			}
			if info.MAC != "" {
				mac = info.MAC
			}
		}
	}
	return strings.TrimSpace(ip), normalizeMAC(mac)
}

// selfLANHostname returns hostname for the LAN self row: os.Hostname(), with
// Iface.Name and finally "x99" as fallbacks.
func (s *Service) selfLANHostname() string {
	if h, err := os.Hostname(); err == nil {
		if h = strings.TrimSpace(h); h != "" {
			return h
		}
	}
	if n := strings.TrimSpace(s.opts.Iface.Name); n != "" {
		return n
	}
	return "x99"
}

// syncSelfLANLocked creates/updates the LAN self row and broadcasts SSE
// events for creation, IP changes and online transitions. The caller holds
// tailnetSyncMu and ingestMu. It never raises a new_device alert.
func (s *Service) syncSelfLANLocked(ctx context.Context, now time.Time) error {
	ip, mac := s.selfLANIdentity()
	if ip == "" || mac == "" {
		// No usable LAN interface (e.g. interface detection failed): there is
		// nothing sensible to represent as the LAN self row.
		s.log.Debug("self lan sync skipped: interface ip/mac unavailable", "ip", ip, "mac", mac)
		return nil
	}
	nowUnix := now.Unix()
	existing, err := s.opts.Store.GetSelfDevice(ctx, scanner.NetworkLAN)
	created := errors.Is(err, store.ErrNotFound)
	if err != nil && !created {
		return err
	}

	// Detect an IP change against the stored row before updating it, so the
	// ip history backfill and ip_change event use the previous IP.
	ipChanged := false
	oldIP := ""
	if !created && existing.IP != "" && existing.IP != ip {
		ipChanged = true
		oldIP = existing.IP
		if _, _, rerr := s.opts.Store.RecordIP(ctx, existing.ID, ip, nowUnix); rerr != nil {
			return rerr
		}
	}

	name := ""
	if created {
		name = selfDeviceName
	}
	dev, err := s.opts.Store.UpsertSelfDevice(ctx, scanner.Device{
		Network:        scanner.NetworkLAN,
		MAC:            mac,
		IP:             ip,
		Hostname:       s.selfLANHostname(),
		Name:           name,
		Vendor:         selfLANVendor,
		Type:           scanner.TypeComputer,
		TypeReason:     selfLANTypeReason,
		TypeConfidence: 0.9,
		Services:       []string{},
		Online:         true,
		FirstSeen:      nowUnix,
		LastSeen:       nowUnix,
	})
	if err != nil {
		return fmt.Errorf("sync self lan device: %w", err)
	}
	if created {
		_, _, _ = s.opts.Store.RecordIP(ctx, dev.ID, ip, nowUnix)
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "seen",
			"首次发现 · "+ip+" · 来源 self", "", nowUnix)
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "online",
			"上线 · "+ip+" · 来源 self", "", nowUnix)
		s.log.Info("self lan device created", "id", dev.ID, "ip", ip, "mac", mac)
	}
	onlineFlipped := !created && !existing.Online
	if ipChanged {
		meta := fmt.Sprintf(`{"ip":%q,"old_ip":%q}`, ip, oldIP)
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "ip_change",
			"IP 变更 "+oldIP+" → "+ip, meta, nowUnix)
		s.log.Info("self lan device ip changed", "old_ip", oldIP, "new_ip", ip)
	}
	if onlineFlipped {
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "online",
			"上线 · "+ip+" · 来源 self", "", nowUnix)
	}
	if created || ipChanged || onlineFlipped {
		if updated, gerr := s.opts.Store.GetDevice(ctx, dev.ID); gerr == nil {
			reason := ""
			switch {
			case onlineFlipped && !created:
				reason = "online"
			case ipChanged && !created:
				reason = "ip_change"
			}
			s.broadcastDeviceEvent(updated, reason)
		}
	}
	if created || ipChanged || onlineFlipped {
		if lerr := s.recomputeLinksLocked(ctx); lerr != nil {
			s.log.Warn("recompute device links after self sync failed", "err", lerr)
		}
	}
	return nil
}

// syncSelfTailnetLocked creates/updates the Tailscale Self row from st.Self.
// The caller holds tailnetSyncMu and ingestMu. Self is always online while
// tailscaled is Running; the self row never raises a new_device alert and is
// not counted in the tailscale PeerCount/OnlineCount summary fields.
func (s *Service) syncSelfTailnetLocked(ctx context.Context, st *tailnet.Status, now time.Time) error {
	if st == nil {
		return nil
	}
	n := st.Self
	if strings.TrimSpace(n.ID) == "" {
		return nil
	}
	ip := n.PrimaryIP()
	nowUnix := now.Unix()
	existing, err := s.opts.Store.GetSelfDevice(ctx, scanner.NetworkTailnet)
	created := errors.Is(err, store.ErrNotFound)
	if err != nil && !created {
		return err
	}

	ipChanged := false
	oldIP := ""
	if !created && existing.IP != "" && ip != "" && existing.IP != ip {
		ipChanged = true
		oldIP = existing.IP
		if _, _, rerr := s.opts.Store.RecordIP(ctx, existing.ID, ip, nowUnix); rerr != nil {
			return rerr
		}
	}

	firstSeen := nowUnix
	if !n.Created.IsZero() {
		if c := n.Created.Unix(); c > 0 && c <= nowUnix {
			firstSeen = c
		}
	}
	name := ""
	if created {
		name = selfDeviceName
	}
	hostname := strings.TrimSpace(n.HostName)
	if hostname == "" {
		hostname = s.selfLANHostname()
	}
	dev, err := s.opts.Store.UpsertSelfDevice(ctx, scanner.Device{
		Network:        scanner.NetworkTailnet,
		TailnetID:      n.ID,
		IP:             ip,
		Hostname:       hostname,
		Name:           name,
		TailnetDNSName: n.DNSName,
		OS:             n.OS,
		Type:           scanner.InferTailnetType(n.OS, n.HostName),
		TypeReason:     tailnetTypeReason(n.OS, n.HostName),
		TypeConfidence: tailnetTypeConfidence(n.OS),
		Services:       []string{"tailscale"},
		Online:         true,
		ExitNode:       n.ExitNode,
		Tags:           n.Tags,
		FirstSeen:      firstSeen,
		LastSeen:       nowUnix,
	})
	if err != nil {
		return fmt.Errorf("sync self tailnet device: %w", err)
	}
	if created {
		if ip != "" {
			_, _, _ = s.opts.Store.RecordIP(ctx, dev.ID, ip, nowUnix)
		}
		body := "首次发现 · " + ip + " · 来源 tailscale"
		if _, err := s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "seen", body, "", nowUnix); err != nil {
			s.log.Debug("self tailnet seen event failed", "err", err)
		}
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "online",
			"上线 · "+ip+" · 来源 tailscale", "", nowUnix)
		s.log.Info("self tailnet device created", "id", dev.ID, "tailnet_id", n.ID, "ip", ip)
	}
	onlineFlipped := !created && !existing.Online
	if ipChanged {
		meta := fmt.Sprintf(`{"ip":%q,"old_ip":%q}`, ip, oldIP)
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "ip_change",
			"IP 变更 "+oldIP+" → "+ip, meta, nowUnix)
		s.log.Info("self tailnet device ip changed", "old_ip", oldIP, "new_ip", ip)
	}
	if onlineFlipped {
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "online",
			"上线 · "+ip+" · 来源 tailscale", "", nowUnix)
		s.log.Info("self tailnet device online", "tailnet_id", n.ID, "ip", ip)
	}
	// The self row was created/updated: refresh the self link and broadcast.
	if created || ipChanged || onlineFlipped {
		if updated, gerr := s.opts.Store.GetDevice(ctx, dev.ID); gerr == nil {
			reason := ""
			switch {
			case onlineFlipped && !created:
				reason = "online"
			case ipChanged && !created:
				reason = "ip_change"
			}
			s.broadcastDeviceEvent(updated, reason)
		}
	}
	return nil
}

// markSelfTailnetOffline flips the existing self tailnet row offline when
// Tailscale is unavailable or not connected. The row itself is kept (history
// and user-assigned name survive). The caller must hold tailnetSyncMu (or be
// in single-threaded startup); it takes ingestMu itself.
func (s *Service) markSelfTailnetOffline(ctx context.Context, reason string, at time.Time) {
	s.ingestMu.Lock()
	defer s.ingestMu.Unlock()
	d, err := s.opts.Store.GetSelfDevice(ctx, scanner.NetworkTailnet)
	if err != nil {
		return
	}
	if !d.Online {
		return
	}
	changed, updated, err := s.opts.Store.SetOnline(ctx, d.ID, false, at.Unix())
	if err != nil {
		s.log.Warn("mark self tailnet device offline failed", "err", err)
		return
	}
	if !changed {
		return
	}
	if reason == "" {
		reason = "Tailscale 不可用"
	}
	_, _ = s.opts.Store.AddDeviceEventAt(ctx, d.ID, "offline", "离线 · "+reason, "", at.Unix())
	s.broadcastDeviceEvent(updated, "offline")
	s.log.Info("self tailnet device offline", "tailnet_id", d.TailnetID, "reason", reason)
}
