package monitor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
)

// TailnetStatuser reads the tailscaled LocalAPI status. *tailnet.Client
// satisfies it; tests use a fake.
type TailnetStatuser interface {
	Status(ctx context.Context) (*tailnet.Status, error)
}

// TailnetWatcher streams tailscaled IPN bus notifications (watch-ipn-bus).
// *tailnet.Client satisfies it; tests use a fake.
type TailnetWatcher interface {
	Watch(ctx context.Context, onEvent func(tailnet.WatchEvent) error) error
}

// TailscaleStatus is the tailnet sync summary exposed under "tailscale" in
// /api/system. LastSyncAt is unix seconds of the last successful sync.
type TailscaleStatus struct {
	Available          bool   `json:"available"`
	Reason             string `json:"reason,omitempty"`
	BackendState       string `json:"backend_state,omitempty"`
	SelfIP             string `json:"self_ip,omitempty"`
	SelfHostname       string `json:"self_hostname,omitempty"`
	SelfDNSName        string `json:"self_dns_name,omitempty"`
	Tailnet            string `json:"tailnet,omitempty"`
	TailnetName        string `json:"tailnet_name,omitempty"`
	MagicDNSSuffix     string `json:"magic_dns_suffix,omitempty"`
	PeerCount          int    `json:"peer_count"`
	OnlineCount        int    `json:"online_count"`
	LastSyncAt         int64  `json:"last_sync_at,omitempty"`
	Error              string `json:"error,omitempty"`
	RefreshIntervalSec int64  `json:"refresh_interval_sec,omitempty"`
}

// defaultTailnetRefresh is used when Options.TailnetRefresh is zero.
const defaultTailnetRefresh = 60 * time.Second

// Reconnect backoff for the watch-ipn-bus stream (1s → 2s → 4s … capped 30s).
const (
	defaultTailnetWatchBackoffMin = time.Second
	defaultTailnetWatchBackoffMax = 30 * time.Second
)

// SetTailnetUnavailable marks tailnet discovery unavailable (for example when
// disabled by configuration). It never affects Capabilities.Degraded.
func (s *Service) SetTailnetUnavailable(reason string) {
	s.setTailnetFailure(reason, "")
}

// TailscaleStatus returns a copy of the current tailnet sync summary.
func (s *Service) TailscaleStatus() TailscaleStatus {
	s.tailnetMu.RLock()
	defer s.tailnetMu.RUnlock()
	st := s.tailnetStatus
	if st.RefreshIntervalSec == 0 {
		st.RefreshIntervalSec = int64(s.tailnetRefresh / time.Second)
	}
	return st
}

func (s *Service) setTailnetCapability(cap TailscaleCapability) {
	s.capsMu.Lock()
	s.caps.Tailscale = cap
	s.capsMu.Unlock()
}

// setTailnetFailure records an unavailable state while keeping the last
// successful snapshot (self IP, counts, last_sync_at) for diagnostics.
func (s *Service) setTailnetFailure(reason, errText string) {
	s.tailnetMu.Lock()
	s.tailnetStatus.Available = false
	s.tailnetStatus.Reason = reason
	s.tailnetStatus.Error = errText
	tailnetName := s.tailnetStatus.Tailnet
	nodeCount := s.tailnetStatus.PeerCount
	s.tailnetMu.Unlock()

	cap := TailscaleCapability{Available: false, Reason: reason, NodeCount: nodeCount, Tailnet: tailnetName}
	s.setTailnetCapability(cap)
}

// tailnetLabel picks the short tailnet identifier for capabilities.
func tailnetLabel(st *tailnet.Status) string {
	if st == nil {
		return ""
	}
	if st.MagicDNSSuffix != "" {
		return st.MagicDNSSuffix
	}
	if st.TailnetName != "" {
		return st.TailnetName
	}
	return st.TailnetStableID
}

// tailnetWatchLoop keeps a long-lived watch-ipn-bus stream to tailscaled and
// applies every push as soon as it arrives (online/offline latency ~1s
// instead of one poll interval). On disconnect/error it reconnects with
// exponential backoff (1s → 2s → … capped at 30s) and logs once per failure
// transition. The periodic tailnetLoop keeps running as a fallback/reconcile.
func (s *Service) tailnetWatchLoop(ctx context.Context) {
	if s.tailnetWatcher == nil {
		return
	}
	backoffMin, backoffMax := s.tailnetWatchBackoff()
	delay := backoffMin
	failing := false
	for {
		if ctx.Err() != nil {
			return
		}
		healthy := false
		err := s.tailnetWatcher.Watch(ctx, func(ev tailnet.WatchEvent) error {
			if !healthy {
				healthy = true
				delay = backoffMin
				if failing {
					s.log.Info("tailscale watch-ipn-bus reconnected")
				}
				failing = false
			}
			s.setTailnetWatchHealthy(true)
			return s.applyTailnetWatchEvent(ctx, ev)
		})
		if ctx.Err() != nil {
			s.setTailnetWatchHealthy(false)
			return
		}
		s.setTailnetWatchHealthy(false)
		if healthy {
			// The stream was healthy and then ended: start a new failure
			// transition right away.
			failing = false
			delay = backoffMin
		}
		if !failing {
			failing = true
			if err != nil {
				s.log.Warn("tailscale watch-ipn-bus disconnected; reconnecting",
					"err", err, "backoff", delay)
			}
		} else {
			s.log.Debug("tailscale watch-ipn-bus reconnect failed", "err", err, "backoff", delay)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay < backoffMax {
			delay *= 2
			if delay > backoffMax {
				delay = backoffMax
			}
		}
	}
}

// tailnetWatchBackoff returns the reconnect backoff bounds (overridable in
// tests through Options).
func (s *Service) tailnetWatchBackoff() (time.Duration, time.Duration) {
	min := s.opts.TailnetWatchBackoffMin
	if min <= 0 {
		min = defaultTailnetWatchBackoffMin
	}
	max := s.opts.TailnetWatchBackoffMax
	if max <= 0 {
		max = defaultTailnetWatchBackoffMax
	}
	if max < min {
		max = min
	}
	return min, max
}

// setTailnetWatchHealthy records whether the watch-ipn-bus stream is
// currently connected (for diagnostics / tests; the periodic poll is
// unaffected).
func (s *Service) setTailnetWatchHealthy(ok bool) {
	s.tailnetMu.Lock()
	s.tailnetWatchHealthy = ok
	s.tailnetMu.Unlock()
}

// TailnetWatchHealthy reports whether the watch-ipn-bus stream is currently
// connected. It is false when watching is disabled or the stream is down
// (the periodic poll still covers that case).
func (s *Service) TailnetWatchHealthy() bool {
	s.tailnetMu.RLock()
	defer s.tailnetMu.RUnlock()
	return s.tailnetWatchHealthy
}

// applyTailnetWatchEvent reconciles one watch-ipn-bus event through the same
// apply path as the periodic /status poll (under tailnetSyncMu). Events whose
// snapshot matches the current state are no-ops (SetOnline/UpdateDeviceIdentity
// are idempotent and only changed rows write events / broadcast SSE).
func (s *Service) applyTailnetWatchEvent(ctx context.Context, ev tailnet.WatchEvent) error {
	if s.tailnet == nil || ev.Snapshot == nil {
		return nil
	}
	if ev.Kind == tailnet.EventError {
		s.log.Warn("tailscale watch-ipn-bus error message", "err", ev.ErrMessage)
		return nil
	}
	s.tailnetSyncMu.Lock()
	defer s.tailnetSyncMu.Unlock()
	if err := s.applyTailnetStatusLocked(ctx, ev.Snapshot, time.Now()); err != nil {
		s.log.Warn("tailscale watch apply failed", "kind", string(ev.Kind), "err", err)
		return nil
	}
	return nil
}

// tailnetLoop runs the periodic tailnet status sync until ctx is canceled.
func (s *Service) tailnetLoop(ctx context.Context) {
	// Initial sync right away (still inside the startup baseline window, so
	// it never raises new-device alerts), then every Refresh period.
	if err := s.syncTailnet(ctx); err != nil && ctx.Err() == nil {
		s.log.Warn("tailscale sync failed", "err", err)
	}
	ticker := time.NewTicker(s.tailnetRefresh)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.syncTailnet(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("tailscale sync failed", "err", err)
			}
		}
	}
}

// syncTailnet reads the Tailscale LocalAPI status (local unix socket only,
// no network traffic) and reconciles the tailnet peers into the store.
//
// The first successful sync in this process is a baseline: nodes discovered
// then are created without new_device alerts. Later syncs alert on newly
// joined peers. Tailnet devices are never added to ARP/ICMP probing; their
// online state comes only from Tailscale's Online flag.
func (s *Service) syncTailnet(ctx context.Context) error {
	if s.tailnet == nil {
		return nil
	}
	s.tailnetSyncMu.Lock()
	defer s.tailnetSyncMu.Unlock()

	st, err := s.tailnet.Status(ctx)
	if err != nil {
		reason := tailnet.UnavailableReason(err)
		s.setTailnetFailure(reason, err.Error())
		// Keep the self tailnet row (history stays) but mark it offline while
		// Tailscale is unreachable.
		s.markSelfTailnetOffline(ctx, reason, time.Now())
		return err
	}
	if !st.Running() {
		reason := fmt.Sprintf("Tailscale 未连接（BackendState=%s）", st.BackendState)
		s.setTailnetFailure(reason, "")
		s.markSelfTailnetOffline(ctx, reason, time.Now())
		return nil
	}

	return s.applyTailnetStatusLocked(ctx, st, time.Now())
}

// applyTailnetStatusLocked reconciles one complete tailnet snapshot into the
// store. It is shared by the periodic /status poll (syncTailnet) and the
// watch-ipn-bus stream (applyTailnetWatchEvent). The caller holds
// tailnetSyncMu.
//
// The first successful apply in this process is the baseline: nodes
// discovered then are created without new_device alerts.
func (s *Service) applyTailnetStatusLocked(ctx context.Context, st *tailnet.Status, now time.Time) error {
	if s.tailnet == nil {
		return nil
	}
	if !st.Running() {
		reason := fmt.Sprintf("Tailscale 未连接（BackendState=%s）", st.BackendState)
		s.setTailnetFailure(reason, "")
		s.markSelfTailnetOffline(ctx, reason, now)
		return nil
	}

	baseline := !s.tailnetBaselineDone
	peers := st.PeerNodes()

	s.ingestMu.Lock()
	// Tailscale Self is the LANtern host itself: upsert its own self row
	// (online while Running, never alerted, not counted as a peer).
	if serr := s.syncSelfTailnetLocked(ctx, st, now); serr != nil {
		s.log.Warn("tailscale self sync failed", "err", serr)
	}
	seen := make(map[string]bool, len(peers))
	for i := range peers {
		seen[peers[i].ID] = true
		if err := s.syncTailnetNode(ctx, peers[i], baseline, now); err != nil {
			s.log.Warn("tailscale sync node failed", "tailnet_id", peers[i].ID, "err", err)
		}
	}
	// Peer nodes that disappeared from the tailnet status (logged out or
	// removed from the tailnet) are marked offline; their rows are kept so
	// history and user-assigned names survive. Guarded on len(peers) > 0:
	// an empty Peer map right after tailscaled reconnects must not flip every
	// known node offline.
	if len(peers) > 0 {
		if existing, lerr := s.opts.Store.ListDevices(ctx); lerr == nil {
			for _, d := range existing {
				if !d.IsTailnet() || d.IsSelf || seen[d.TailnetID] || !d.Online {
					continue
				}
				changed, updated, serr := s.opts.Store.SetOnline(ctx, d.ID, false, now.Unix())
				if serr != nil {
					s.log.Warn("mark vanished tailnet node offline failed", "tailnet_id", d.TailnetID, "err", serr)
					continue
				}
				if changed {
					_, _ = s.opts.Store.AddDeviceEventAt(ctx, d.ID, "offline",
						"离线 · 节点已不在 Tailscale 状态中", "", now.Unix())
					s.broadcastDeviceEvent(updated, "offline")
					s.log.Info("tailnet device vanished from status", "tailnet_id", d.TailnetID)
				}
			}
		}
	}
	// Recompute LAN <-> Tailnet associations after the peer rows are up to
	// date (still holding tailnetSyncMu + ingestMu, matching the lock order).
	if rerr := s.recomputeLinksLocked(ctx); rerr != nil {
		s.log.Warn("recompute device links after tailnet sync failed", "err", rerr)
	}
	if merr := s.recomputeMergesLocked(ctx); merr != nil {
		s.log.Warn("recompute device merges after tailnet sync failed", "err", merr)
	}
	s.ingestMu.Unlock()
	s.tailnetBaselineDone = true

	status := TailscaleStatus{
		Available:          true,
		BackendState:       st.BackendState,
		SelfIP:             st.Self.PrimaryIP(),
		SelfHostname:       st.Self.HostName,
		SelfDNSName:        st.Self.DNSName,
		Tailnet:            tailnetLabel(st),
		TailnetName:        st.TailnetName,
		MagicDNSSuffix:     st.MagicDNSSuffix,
		PeerCount:          len(peers),
		OnlineCount:        st.OnlinePeerCount(),
		LastSyncAt:         now.Unix(),
		RefreshIntervalSec: int64(s.tailnetRefresh / time.Second),
	}
	s.tailnetMu.Lock()
	s.tailnetStatus = status
	s.tailnetMu.Unlock()

	s.setTailnetCapability(TailscaleCapability{
		Available: true,
		NodeCount: len(peers),
		Tailnet:   status.Tailnet,
	})
	return nil
}

// syncTailnetNode creates or updates one tailnet peer device. The caller holds
// ingestMu and tailnetSyncMu.
func (s *Service) syncTailnetNode(ctx context.Context, n tailnet.Node, baseline bool, now time.Time) error {
	if n.ID == "" {
		return nil
	}
	ip := n.PrimaryIP()
	alertKey := "tailscale:" + n.ID
	nowUnix := now.Unix()

	lastSeenUnix := nowUnix
	if !n.Online && !n.LastSeen.IsZero() {
		if ls := n.LastSeen.Unix(); ls > 0 && ls <= nowUnix {
			lastSeenUnix = ls
		}
	}

	existing, err := s.opts.Store.GetDeviceByTailnetID(ctx, n.ID)
	created := false
	if errors.Is(err, store.ErrNotFound) {
		dev, c, ierr := s.opts.Store.InsertDeviceIfMissing(ctx, scanner.Device{
			Network:        scanner.NetworkTailnet,
			TailnetID:      n.ID,
			IP:             ip,
			Hostname:       n.HostName,
			TailnetDNSName: n.DNSName,
			OS:             n.OS,
			Type:           scanner.InferTailnetType(n.OS, n.HostName),
			TypeReason:     tailnetTypeReason(n.OS, n.HostName),
			TypeConfidence: tailnetTypeConfidence(n.OS),
			Online:         false,
			ExitNode:       n.ExitNode,
			Tags:           n.Tags,
			CurAddr:        n.CurAddr,
			Services:       []string{"tailscale"},
			FirstSeen:      nowUnix,
			LastSeen:       lastSeenUnix,
		})
		if ierr != nil {
			return ierr
		}
		existing, created = dev, c
		if created {
			_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "seen",
				"首次发现 · "+ip+" · 来源 tailscale", "", nowUnix)
			s.log.Info("new tailnet device discovered",
				"tailnet_id", n.ID, "hostname", n.HostName, "ip", ip, "os", n.OS)
			if !baseline && s.policy.ShouldAlert(alertKey, false) {
				s.emitTailnetNewDeviceAlert(ctx, dev)
			}
		}
	} else if err != nil {
		return err
	}

	// IP history (tailnet address is stable but may change on re-registration).
	ipChanged, oldIP, rerr := s.opts.Store.RecordIP(ctx, existing.ID, ip, nowUnix)
	if rerr != nil {
		return rerr
	}
	if ipChanged {
		meta := fmt.Sprintf(`{"ip":%q,"old_ip":%q}`, ip, oldIP)
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, existing.ID, "ip_change",
			"IP 变更 "+oldIP+" → "+ip, meta, nowUnix)
	}

	exitNode := n.ExitNode
	seenAt := lastSeenUnix
	if n.Online {
		seenAt = nowUnix
	}
	curAddr := strings.TrimSpace(n.CurAddr)
	if ierr := s.opts.Store.UpdateDeviceIdentity(ctx, existing.ID, store.DeviceIdentity{
		IP:             ip,
		Hostname:       n.HostName,
		Type:           scanner.InferTailnetType(n.OS, n.HostName),
		TypeReason:     tailnetTypeReason(n.OS, n.HostName),
		TypeConfidence: tailnetTypeConfidence(n.OS),
		Services:       []string{"tailscale"},
		TailnetDNSName: n.DNSName,
		OS:             n.OS,
		ExitNode:       &exitNode,
		Tags:           n.Tags,
		CurAddr:        &curAddr,
		SeenAt:         seenAt,
	}); ierr != nil {
		return ierr
	}
	if curAddr != existing.CurAddr {
		// Direct LAN address (used for auto_cur_addr linking) may have
		// appeared or disappeared (relay fallback): recompute at the end of
		// the sync, and notify the UI that the device changed.
		if updated, gerr := s.opts.Store.GetDevice(ctx, existing.ID); gerr == nil {
			s.broadcastDeviceEvent(updated, "cur_addr")
		}
	}

	// Online state: Tailscale's Online flag is authoritative (no probing).
	if n.Online {
		changed, updated, serr := s.opts.Store.SetOnline(ctx, existing.ID, true, nowUnix)
		if serr != nil {
			return serr
		}
		if changed || created {
			// Broadcast on the first observation too so the UI shows the
			// node online immediately (matching a newly discovered LAN host).
			_, _ = s.opts.Store.AddDeviceEventAt(ctx, existing.ID, "online",
				"上线 · "+ip+" · 来源 tailscale", "", nowUnix)
			s.broadcastDeviceEvent(updated, "online")
			s.log.Info("tailnet device online", "tailnet_id", n.ID, "hostname", n.HostName, "ip", ip)
		}
	} else {
		changed, updated, serr := s.opts.Store.SetOnline(ctx, existing.ID, false, lastSeenUnix)
		if serr != nil {
			return serr
		}
		if changed {
			_, _ = s.opts.Store.AddDeviceEventAt(ctx, existing.ID, "offline",
				"离线 · Tailscale 报告离线", "", nowUnix)
			s.broadcastDeviceEvent(updated, "offline")
			s.log.Info("tailnet device offline", "tailnet_id", n.ID, "hostname", n.HostName, "ip", ip)
		}
	}

	// Broadcast create / IP change so the UI refreshes.
	if created || ipChanged {
		if updated, gerr := s.opts.Store.GetDevice(ctx, existing.ID); gerr == nil {
			reason := ""
			if ipChanged && !created {
				reason = "ip_change"
			}
			s.broadcastDeviceEvent(updated, reason)
		}
	}
	return nil
}

func (s *Service) emitTailnetNewDeviceAlert(ctx context.Context, dev scanner.Device) {
	body := dev.IP + " · " + dev.Hostname + " · Tailscale"
	if dev.OS != "" {
		body += "（" + dev.OS + "）"
	}
	if _, err := s.opts.Center.Notify(ctx, "new_device", "发现新设备", body, &dev.ID); err != nil {
		s.log.Warn("tailnet new device notification failed", "err", err)
		return
	}
	s.log.Info("new tailnet device alert sent", "tailnet_id", dev.TailnetID, "ip", dev.IP)
}

// ForgetTailnetNode clears the in-process alert memory for a tailnet node
// (called when the device is deleted so a later rejoin can alert again).
func (s *Service) ForgetTailnetNode(tailnetID string) {
	if tailnetID == "" {
		return
	}
	s.policy.Forget("tailscale:" + tailnetID)
}

// tailnetTypeReason explains how a tailnet node's type was inferred. Tailnet
// peers are not fingerprinted (they are outside the LAN), so the Tailscale
// reported OS and hostname are the only evidence.
func tailnetTypeReason(osName, hostname string) string {
	osName = strings.TrimSpace(osName)
	if osName != "" {
		return "Tailscale 节点 OS=" + osName
	}
	if strings.TrimSpace(hostname) != "" {
		return "Tailscale 节点（按主机名推断）"
	}
	return "Tailscale 节点（默认按电脑处理）"
}

func tailnetTypeConfidence(osName string) float64 {
	if strings.TrimSpace(osName) != "" {
		return 0.9
	}
	return 0.6
}
