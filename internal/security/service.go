// Package security implements LANtern's Phase 3 passive network-security
// checks: ARP/IP conflict and gateway-MAC observation (strictly passive: it
// only inspects neighbor-table / discovery observations), and the public
// exposure self-check (UPnP mappings + local listening sockets).
package security

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// Event kinds written to security_events.
const (
	KindIPConflict         = "ip_conflict"
	KindGatewayMACChanged  = "gateway_mac_changed"
	KindRogueRouter        = "rogue_router"
	KindARPAnomaly         = "arp_anomaly"
	KindMultiIP            = "multi_ip"
	KindAcceptedGateway    = "accepted_gateway"
	KindExposureRiskChange = "exposure_risk_changed" // SSE only, not persisted
)

// Severities.
const (
	SeverityInfo   = "info"
	SeverityLow    = "low"
	SeverityMedium = "medium"
	SeverityHigh   = "high"
)

// Risk levels.
const (
	RiskNone   = "none"
	RiskLow    = "low"
	RiskMedium = "medium"
	RiskHigh   = "high"
)

// Settings keys for the gateway MAC baseline.
const (
	SettingGatewayIP      = "security.gateway.ip"
	SettingGatewayMAC     = "security.gateway.baseline_mac"
	SettingGatewayAt      = "security.gateway.baseline_at"
	SettingGatewayCurrent = "security.gateway.current_mac"
)

// Default thresholds.
const (
	DefaultWindow          = 10 * time.Minute
	DefaultCooldown        = 30 * time.Minute
	DefaultConflictMinSeen = 2
	DefaultMultiIPMax      = 3
	DefaultRetention       = 30 * 24 * time.Hour
	DefaultMiniCheckDelay  = 6 * time.Second
)

// MappingView is one UPnP mapping from the provider (decoupled from upnp pkg).
type MappingView struct {
	Protocol     string
	ExternalPort int
	InternalPort int
	InternalIP   string
	Description  string
	Owned        bool
	Deletable    bool
}

// UPnPProvider supplies UPnP mapping enumeration and the public IP without
// importing the upnp package (which itself imports monitor).
type UPnPProvider interface {
	// ExposureMappings returns the current router mappings, whether UPnP is
	// available and a reason when it is not.
	ExposureMappings(ctx context.Context) ([]MappingView, bool, string)
	// PublicIP returns the last known public IP ("" when unknown).
	PublicIP(ctx context.Context) string
}

// Options configures the security Service.
type Options struct {
	Store  *store.Store
	Center *notify.Center
	Logger *slog.Logger
	// Now is the clock (tests); defaults to time.Now.
	Now func() time.Time

	// GatewayIP is the default gateway IPv4 (from the LAN interface).
	GatewayIP string
	// SelfIP / SelfMAC identify this host; observations matching them are
	// ignored by the ARP observer.
	SelfIP  string
	SelfMAC string
	// LocalIPs overrides the set of this host's IPv4 addresses (tests); nil
	// detects them from the network interfaces.
	LocalIPs []string

	// UPnP supplies router mappings + public IP; nil = UPnP not wired (the
	// exposure check degrades with a note).
	UPnP UPnPProvider
	// ProcNetDir overrides /proc/net (tests).
	ProcNetDir string
	// ReadNeighbors, when set, is called once in Start to seed the gateway
	// baseline and initial observations without waiting for a probe round.
	ReadNeighbors func() ([]scanner.NeighborEntry, error)

	// ARP detection tuning (zero = defaults).
	Window          time.Duration
	Cooldown        time.Duration
	ConflictMinSeen int
	MultiIPMax      int
	Retention       time.Duration
	// ExposureDelay delays the initial exposure self-check after Start
	// (default 6s so the UPnP initial discovery has a chance to finish).
	ExposureDelay time.Duration
	// DisableNotify suppresses in-app notifications (tests).
	DisableNotify bool
	// ExposureProbeURL, when non-empty (LANTERN_EXPOSURE_PROBE_URL), makes
	// the exposure self-check GET this URL (3s timeout, no redirects) and
	// report status/title for external reachability hints.
	ExposureProbeURL string
}

type macObs struct {
	count int
	first time.Time
	last  time.Time
}

type ipRec struct {
	macs map[string]*macObs
}

type macRec struct {
	ips map[string]*macObs
}

// Service owns the passive ARP security observer and the exposure self-check.
type Service struct {
	opts   Options
	store  *store.Store
	center *notify.Center
	log    *slog.Logger
	now    func() time.Time

	mu       sync.Mutex
	byIP     map[string]*ipRec
	byMAC    map[string]*macRec
	cooldown map[string]time.Time

	gwMu         sync.RWMutex
	gwIP         string
	gwBaseline   string
	gwBaselineAt int64
	gwCurrent    string

	lastCheckAt      int64
	lastPruneAt      time.Time
	lastExposureRisk string

	exposureMu sync.Mutex // serializes exposure checks

	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// New builds the security service.
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Window <= 0 {
		opts.Window = DefaultWindow
	}
	if opts.Cooldown <= 0 {
		opts.Cooldown = DefaultCooldown
	}
	if opts.ConflictMinSeen <= 0 {
		opts.ConflictMinSeen = DefaultConflictMinSeen
	}
	if opts.MultiIPMax <= 0 {
		opts.MultiIPMax = DefaultMultiIPMax
	}
	if opts.Retention <= 0 {
		opts.Retention = DefaultRetention
	}
	if opts.ExposureDelay < 0 {
		opts.ExposureDelay = 0
	}
	if opts.ExposureDelay == 0 {
		opts.ExposureDelay = DefaultMiniCheckDelay
	}
	if opts.ProcNetDir == "" {
		opts.ProcNetDir = "/proc/net"
	}
	s := &Service{
		opts:     opts,
		store:    opts.Store,
		center:   opts.Center,
		log:      opts.Logger,
		now:      opts.Now,
		byIP:     map[string]*ipRec{},
		byMAC:    map[string]*macRec{},
		cooldown: map[string]time.Time{},
		gwIP:     opts.GatewayIP,
	}
	return s
}

// SetUPnPProvider registers the UPnP mapping/public-IP provider after
// construction (main wires upnp.Service once it is created).
func (s *Service) SetUPnPProvider(p UPnPProvider) {
	s.opts.UPnP = p
}

// Start loads the persisted gateway baseline, performs an initial passive
// neighbor observation when ReadNeighbors is wired, purges expired events and
// schedules the initial exposure self-check. It returns immediately.
func (s *Service) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.loadGatewayState(runCtx)
	if s.opts.ReadNeighbors != nil {
		if entries, err := s.opts.ReadNeighbors(); err == nil {
			s.ObserveNeighbors(entries)
		} else {
			s.log.Debug("security: initial neighbor read failed", "err", err)
		}
	}
	if cutoff := s.now().Add(-s.opts.Retention).Unix(); cutoff > 0 {
		nctx, ncancel := context.WithTimeout(runCtx, 2*time.Second)
		if n, err := s.store.PurgeSecurityEventsBefore(nctx, cutoff); err != nil {
			s.log.Warn("security: purge events failed", "err", err)
		} else if n > 0 {
			s.log.Info("security: purged old events", "count", n)
		}
		ncancel()
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		delay := s.opts.ExposureDelay
		if delay > 0 {
			t := time.NewTimer(delay)
			defer t.Stop()
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
			}
		}
		cctx, ccancel := context.WithTimeout(runCtx, 12*time.Second)
		defer ccancel()
		if _, err := s.CheckExposure(cctx); err != nil && runCtx.Err() == nil {
			s.log.Warn("security: initial exposure check failed", "err", err)
		}
	}()
	return nil
}

// Stop cancels background work and waits briefly for it to finish.
func (s *Service) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		s.log.Warn("security: stop timed out waiting for goroutines")
	}
}

func (s *Service) loadGatewayState(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	ip := s.opts.GatewayIP
	if v, ok, err := s.store.GetSetting(cctx, SettingGatewayIP); err == nil && ok && v != "" && ip == "" {
		ip = v
	}
	mac, _, _ := s.store.GetSetting(cctx, SettingGatewayMAC)
	atStr, _, _ := s.store.GetSetting(cctx, SettingGatewayAt)
	cur, _, _ := s.store.GetSetting(cctx, SettingGatewayCurrent)
	var at int64
	_, _ = fmt.Sscanf(strings.TrimSpace(atStr), "%d", &at)
	s.gwMu.Lock()
	if ip != "" {
		s.gwIP = ip
	}
	s.gwBaseline = strings.ToLower(strings.TrimSpace(mac))
	s.gwBaselineAt = at
	if s.gwCurrent == "" {
		s.gwCurrent = strings.ToLower(strings.TrimSpace(cur))
	}
	s.gwMu.Unlock()
}

func (s *Service) persistGateway(ctx context.Context, ip, baseline string, at int64, current string) {
	cctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if ip != "" {
		_ = s.store.SetSetting(cctx, SettingGatewayIP, ip)
	}
	if baseline != "" {
		_ = s.store.SetSetting(cctx, SettingGatewayMAC, baseline)
		_ = s.store.SetSetting(cctx, SettingGatewayAt, fmt.Sprintf("%d", at))
	}
	if current != "" {
		_ = s.store.SetSetting(cctx, SettingGatewayCurrent, current)
	}
}

// ObserveNeighbors feeds one neighbor-table snapshot into the passive ARP
// observer. It never sends packets.
func (s *Service) ObserveNeighbors(entries []scanner.NeighborEntry) {
	if len(entries) == 0 {
		return
	}
	var routers []scanner.NeighborEntry
	for _, e := range entries {
		if !e.Valid() || e.State == "INCOMPLETE" || e.State == "FAILED" {
			continue
		}
		if e.IsRouter {
			routers = append(routers, e)
			// Without a configured gateway IP, the kernel's NTF_ROUTER flag is
			// the best hint for which neighbor is the gateway.
			s.gwMu.Lock()
			if s.gwIP == "" {
				s.gwIP = e.IP
			}
			s.gwMu.Unlock()
		}
		s.observe(e.IP, e.MAC, "neighbor")
	}
	s.checkRogueRouters(routers)
	s.markChecked()
}

// ObserveIPMAC feeds one IP→MAC observation from ARP sweep results, mDNS/SSDP
// resolved devices, or device online/offline events.
func (s *Service) ObserveIPMAC(ip, mac, source string) {
	s.observe(ip, mac, source)
}

func (s *Service) markChecked() {
	now := s.now().Unix()
	s.mu.Lock()
	if now > s.lastCheckAt {
		s.lastCheckAt = now
	}
	s.mu.Unlock()
}

// observe records one IP↔MAC sighting and runs the passive detectors.
func (s *Service) observe(ip, mac, source string) {
	ip = strings.TrimSpace(ip)
	mac = normalizeMAC(mac)
	if ip == "" || mac == "" || !validIP(ip) || !validMAC(mac) {
		return
	}
	if s.opts.SelfIP != "" && ip == s.opts.SelfIP && strings.EqualFold(mac, normalizeMAC(s.opts.SelfMAC)) {
		return
	}
	now := s.now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pruneLocked(now)

	// Gateway baseline / change detection first (so the conflict checks can
	// treat the gateway specially).
	s.observeGatewayLocked(ip, mac, source, now)

	// ip → MACs in window.
	rec := s.byIP[ip]
	if rec == nil {
		rec = &ipRec{macs: map[string]*macObs{}}
		s.byIP[ip] = rec
	}
	pruneMacObs(rec.macs, now, s.opts.Window)
	ipSeen := rec.macs[mac]
	if ipSeen == nil {
		ipSeen = &macObs{first: now}
		rec.macs[mac] = ipSeen
	}
	ipSeen.count++
	ipSeen.last = now

	// MAC → IPs in window.
	mrec := s.byMAC[mac]
	if mrec == nil {
		mrec = &macRec{ips: map[string]*macObs{}}
		s.byMAC[mac] = mrec
	}
	pruneMacObs(mrec.ips, now, s.opts.Window)
	macSeen := mrec.ips[ip]
	if macSeen == nil {
		macSeen = &macObs{first: now}
		mrec.ips[ip] = macSeen
	}
	macSeen.count++
	macSeen.last = now

	// --- IP conflict: one IP with >= 2 distinct MACs, each seen >= minSeen
	// in the window (a single stray/spoofed packet does not alert).
	if len(rec.macs) >= 2 {
		var cands []string
		for m, o := range rec.macs {
			if o.count >= s.opts.ConflictMinSeen {
				cands = append(cands, m)
			}
		}
		if len(cands) >= 2 {
			sort.Strings(cands)
			macA, macB := cands[0], cands[len(cands)-1]
			pairKey := macA + "|" + macB
			cdKey := "ip_conflict|" + ip + "|" + pairKey
			if s.allowLocked(cdKey, now) {
				detail := fmt.Sprintf("IP %s 在 %s 窗口内出现多个 MAC：%s 与 %s", ip, s.opts.Window, macA, macB)
				title := fmt.Sprintf("疑似 IP 冲突：%s 出现多个 MAC（%s 与 %s）", ip, macA, macB)
				meta := map[string]any{"ip": ip, "macs": cands, "old_mac": macA, "new_mac": macB, "source": source}
				s.emitLocked(context.Background(), KindIPConflict, SeverityMedium, ip, macB, title, detail, meta, cdKey)
			}
		}
	}

	// --- multi_ip: one MAC appearing on > MultiIPMax IPs (observation only,
	// info severity; not an alert). A MAC on 2..N IPs is normal (IPv6, VLANs,
	// DHCP moves), so only record when the count crosses the threshold.
	if len(mrec.ips) == s.opts.MultiIPMax+1 {
		ips := make([]string, 0, len(mrec.ips))
		for p := range mrec.ips {
			ips = append(ips, p)
		}
		sort.Strings(ips)
		cdKey := "multi_ip|" + mac
		if s.allowLocked(cdKey, now) {
			detail := fmt.Sprintf("MAC %s 同时出现在 %d 个 IP：%s", mac, len(ips), strings.Join(ips, ", "))
			meta := map[string]any{"mac": mac, "ips": ips, "count": len(ips)}
			s.emitLocked(context.Background(), KindMultiIP, SeverityInfo, ip, mac, "同一 MAC 对应多个 IP", detail, meta, cdKey)
		}
	}

	// --- arp_anomaly: a MAC seen on > MultiIPMax+2 IPs is unusual enough to
	// flag low severity (e.g. a proxy-ARP or spoofing device).
	if len(mrec.ips) == s.opts.MultiIPMax+3 {
		ips := make([]string, 0, len(mrec.ips))
		for p := range mrec.ips {
			ips = append(ips, p)
		}
		sort.Strings(ips)
		cdKey := "arp_anomaly|" + mac
		if s.allowLocked(cdKey, now) {
			detail := fmt.Sprintf("MAC %s 声称拥有 %d 个 IP（%s），可能存在代理 ARP 或欺骗", mac, len(ips), strings.Join(ips, ", "))
			meta := map[string]any{"mac": mac, "ips": ips, "count": len(ips)}
			s.emitLocked(context.Background(), KindARPAnomaly, SeverityLow, ip, mac, "ARP 表异常：同一 MAC 对应大量 IP", detail, meta, cdKey)
		}
	}
}

// observeGatewayLocked writes/checks the gateway baseline. Caller holds s.mu.
func (s *Service) observeGatewayLocked(ip, mac, source string, now time.Time) {
	s.gwMu.Lock()
	gwIP := s.gwIP
	if gwIP == "" {
		gwIP = s.opts.GatewayIP
	}
	isGatewayIP := gwIP != "" && ip == gwIP
	if isGatewayIP {
		prevBaseline := s.gwBaseline
		prevCurrent := s.gwCurrent
		s.gwIP = gwIP
		s.gwCurrent = mac
		if prevBaseline == "" {
			// First baseline: persist silently, never alert.
			s.gwBaseline = mac
			s.gwBaselineAt = now.Unix()
			s.gwMu.Unlock()
			s.persistGateway(context.Background(), gwIP, mac, now.Unix(), mac)
			s.log.Info("security: gateway MAC baseline recorded", "ip", gwIP, "mac", mac)
			return
		}
		changed := !strings.EqualFold(prevBaseline, mac)
		s.gwMu.Unlock()
		if prevCurrent != mac {
			s.persistGateway(context.Background(), gwIP, "", 0, mac)
		}
		if changed && prevCurrent != mac {
			cdKey := "gateway_mac_changed|" + gwIP
			if s.allowLocked(cdKey, now) {
				detail := fmt.Sprintf("网关 %s 的 MAC 从 %s 变为 %s。若并非更换路由器，请警惕 ARP 欺骗/中间人攻击；确认无误后可“接受新网关 MAC”。", gwIP, prevBaseline, mac)
				title := fmt.Sprintf("网关 MAC 变化：%s → %s", prevBaseline, mac)
				meta := map[string]any{"ip": gwIP, "old_mac": prevBaseline, "new_mac": mac, "source": source}
				s.emitLocked(context.Background(), KindGatewayMACChanged, SeverityHigh, gwIP, mac, title, detail, meta, cdKey)
			}
		}
		return
	}
	// Non-gateway observation: remember the current gateway MAC if unknown.
	if s.gwCurrent == "" && s.gwBaseline != "" {
		s.gwCurrent = s.gwBaseline
	}
	s.gwMu.Unlock()
}

// checkRogueRouters flags neighbor entries that carry the NTF_ROUTER flag but
// are not the known gateway / gateway MAC.
func (s *Service) checkRogueRouters(routers []scanner.NeighborEntry) {
	if len(routers) == 0 {
		return
	}
	s.gwMu.RLock()
	gwIP := s.gwIP
	if gwIP == "" {
		gwIP = s.opts.GatewayIP
	}
	baseline := s.gwBaseline
	current := s.gwCurrent
	s.gwMu.RUnlock()
	now := s.now()
	for _, e := range routers {
		ip := strings.TrimSpace(e.IP)
		mac := normalizeMAC(e.MAC)
		if ip == "" || mac == "" || !validMAC(mac) {
			continue
		}
		if ip == gwIP {
			continue
		}
		if strings.EqualFold(mac, baseline) || strings.EqualFold(mac, current) {
			continue
		}
		s.mu.Lock()
		cdKey := "rogue_router|" + mac
		if s.allowLocked(cdKey, now) {
			detail := fmt.Sprintf("邻居 %s (%s) 带有路由器通告标志（NTF_ROUTER），但并非已知网关 %s（%s），可能存在伪造路由器/旁路由。", ip, mac, gwIP, baseline)
			meta := map[string]any{"ip": ip, "mac": mac, "gateway_ip": gwIP, "gateway_mac": baseline}
			s.emitLocked(context.Background(), KindRogueRouter, SeverityMedium, ip, mac, "发现非网关设备声称路由器", detail, meta, cdKey)
		}
		s.mu.Unlock()
	}
}

func (s *Service) allowLocked(key string, now time.Time) bool {
	if last, ok := s.cooldown[key]; ok && now.Sub(last) < s.opts.Cooldown {
		return false
	}
	s.cooldown[key] = now
	return true
}

// emitLocked persists a security event, notifies the in-app center and
// broadcasts the SSE security event. Caller holds s.mu. cooldownKey is only
// used for logging here (cooldown was already recorded by allowLocked).
func (s *Service) emitLocked(ctx context.Context, kind, severity, ip, mac, title, detail string, meta map[string]any, cooldownKey string) {
	now := s.now()
	metaBytes, _ := json.Marshal(meta)
	ev, err := s.store.InsertSecurityEvent(ctx, store.SecurityEvent{
		TS: now.Unix(), Kind: kind, Severity: severity, IP: ip, MAC: mac,
		Detail: detail, Meta: string(metaBytes),
	})
	if err != nil {
		s.log.Warn("security: insert event failed", "kind", kind, "err", err)
	}
	s.log.Info("security event", "kind", kind, "severity", severity, "ip", ip, "mac", mac, "detail", detail)
	if s.center != nil && !s.opts.DisableNotify && severity != SeverityInfo {
		nctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if _, err := s.center.Notify(nctx, "security", title, detail, nil); err != nil {
			s.log.Warn("security: notify failed", "err", err)
		}
		cancel()
	}
	s.broadcastEvent(ev, kind, severity, ip, mac, title, detail, meta)
}

func (s *Service) broadcastEvent(ev store.SecurityEvent, kind, severity, ip, mac, title, detail string, meta map[string]any) {
	if s.center == nil {
		return
	}
	now := s.now().Unix()
	at := ev.TS
	if at == 0 {
		at = now
	}
	payload := map[string]any{
		"id": ev.ID, "kind": kind, "severity": severity, "ip": ip, "mac": mac,
		"title": title, "detail": detail, "meta": meta, "ts": at, "at": at,
	}
	s.center.Broadcast(notify.Event{Type: notify.EventSecurity, Payload: payload, At: at})
}

// pruneLocked expires window state and cooldowns; runs at most once per
// window so the top-level maps do not grow forever on long uptimes.
func (s *Service) pruneLocked(now time.Time) {
	if !s.lastPruneAt.IsZero() && now.Sub(s.lastPruneAt) < s.opts.Window {
		return
	}
	s.lastPruneAt = now
	for ip, rec := range s.byIP {
		pruneMacObs(rec.macs, now, s.opts.Window)
		if len(rec.macs) == 0 {
			delete(s.byIP, ip)
		}
	}
	for mac, rec := range s.byMAC {
		pruneMacObs(rec.ips, now, s.opts.Window)
		if len(rec.ips) == 0 {
			delete(s.byMAC, mac)
		}
	}
	for k, at := range s.cooldown {
		if now.Sub(at) >= s.opts.Cooldown {
			delete(s.cooldown, k)
		}
	}
}

func pruneMacObs(m map[string]*macObs, now time.Time, window time.Duration) {
	cutoff := now.Add(-window)
	for k, o := range m {
		if o.last.Before(cutoff) {
			delete(m, k)
		}
	}
}

func normalizeMAC(raw string) string {
	m, err := scanner.NormalizeMAC(raw)
	if err != nil {
		return ""
	}
	return m
}

func validMAC(mac string) bool {
	if scanner.IsZeroMAC(mac) || scanner.IsBroadcastMAC(mac) || scanner.IsMulticastMAC(mac) {
		return false
	}
	return true
}

func validIP(ip string) bool {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return false
	}
	return !scanner.IsIgnoredIPv4(a)
}

func riskRank(r string) int {
	switch r {
	case RiskHigh:
		return 3
	case RiskMedium:
		return 2
	case RiskLow:
		return 1
	}
	return 0
}

func maxRisk(a, b string) string {
	if riskRank(b) > riskRank(a) {
		return b
	}
	return a
}

func severityToRisk(sev string) string {
	switch sev {
	case SeverityHigh:
		return RiskHigh
	case SeverityMedium:
		return RiskMedium
	case SeverityLow:
		return RiskLow
	}
	return RiskNone
}

// GatewayStatus is the gateway portion of GET /api/security/status.
type GatewayStatus struct {
	IP          string `json:"ip"`
	MAC         string `json:"mac"`
	BaselineMAC string `json:"baseline_mac"`
	MACMatches  bool   `json:"mac_matches"`
	BaselineAt  int64  `json:"baseline_at"`
}

// ExposureBrief is the exposure summary embedded in the status response.
type ExposureBrief struct {
	Risk      string `json:"risk"`
	Score     int    `json:"score"`
	CheckedAt int64  `json:"checked_at"`
}

// Status is the GET /api/security/status payload.
type Status struct {
	OK           bool           `json:"ok"`
	Risk         string         `json:"risk"`
	Gateway      GatewayStatus  `json:"gateway"`
	LastCheckAt  int64          `json:"last_check_at"`
	Events24h    int            `json:"events_24h"`
	UnackedHigh  int            `json:"unacked_high"`
	CountsByKind map[string]int `json:"counts_by_kind"`
	Exposure     ExposureBrief  `json:"exposure"`
}

// Status computes the current security posture: recent unacknowledged events
// plus the cached exposure risk, taking the higher risk level.
func (s *Service) Status(ctx context.Context) (Status, error) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	now := s.now().Unix()
	from := now - 24*3600
	st := Status{
		Risk:         RiskNone,
		LastCheckAt:  s.lastCheckTime(),
		CountsByKind: map[string]int{},
		Exposure:     ExposureBrief{Risk: RiskNone},
	}
	s.gwMu.RLock()
	st.Gateway = GatewayStatus{
		IP: s.gwIP, MAC: s.gwCurrent, BaselineMAC: s.gwBaseline,
		BaselineAt: s.gwBaselineAt,
	}
	s.gwMu.RUnlock()
	st.Gateway.MACMatches = st.Gateway.BaselineMAC == "" || st.Gateway.MAC == "" || strings.EqualFold(st.Gateway.MAC, st.Gateway.BaselineMAC)

	byKind, bySev, err := s.store.SecurityEventCounts(cctx, store.SecurityEventFilter{From: from, To: now + 1})
	if err != nil {
		return st, err
	}
	st.CountsByKind = byKind
	st.Events24h = bySev[SeverityInfo] + bySev[SeverityLow] + bySev[SeverityMedium] + bySev[SeverityHigh]
	if n, err := s.store.CountUnackedSecurityEvents(cctx, 0, SeverityHigh); err == nil {
		st.UnackedHigh = n
	}
	recent, err := s.store.ListSecurityEvents(cctx, store.SecurityEventFilter{From: from, To: now + 1, Limit: 500})
	if err != nil {
		return st, err
	}
	for _, ev := range recent {
		if ev.AckedAt != nil || ev.Severity == SeverityInfo {
			continue
		}
		st.Risk = maxRisk(st.Risk, severityToRisk(ev.Severity))
	}
	// An ongoing gateway baseline mismatch keeps the risk high until the new
	// gateway MAC is accepted.
	if !st.Gateway.MACMatches {
		st.Risk = maxRisk(st.Risk, RiskHigh)
	}
	if snap, ok, err := s.loadExposure(cctx); err == nil && ok {
		st.Exposure = ExposureBrief{Risk: snap.Summary.Risk, Score: snap.Summary.Score, CheckedAt: snap.CheckedAt}
		st.Risk = maxRisk(st.Risk, snap.Summary.Risk)
	}
	st.OK = st.Risk != RiskHigh
	return st, nil
}

func (s *Service) lastCheckTime() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCheckAt
}

// AcceptGateway updates the gateway MAC baseline to the currently observed
// gateway MAC, records an accepted_gateway info event and acknowledges the
// outstanding gateway_mac_changed events.
func (s *Service) AcceptGateway(ctx context.Context) (Status, error) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	now := s.now().Unix()
	s.gwMu.Lock()
	ip := s.gwIP
	if ip == "" {
		ip = s.opts.GatewayIP
	}
	current := s.gwCurrent
	old := s.gwBaseline
	if current == "" {
		s.gwMu.Unlock()
		return s.Status(ctx)
	}
	s.gwBaseline = current
	s.gwBaselineAt = now
	s.gwIP = ip
	s.gwMu.Unlock()
	s.persistGateway(cctx, ip, current, now, current)

	detail := fmt.Sprintf("已接受网关 %s 的新 MAC 基线 %s", ip, current)
	if old != "" && old != current {
		detail = fmt.Sprintf("已接受网关 %s 的新 MAC 基线 %s（原基线 %s）", ip, current, old)
	}
	s.mu.Lock()
	s.emitLocked(cctx, KindAcceptedGateway, SeverityInfo, ip, current, "已接受新网关 MAC", detail,
		map[string]any{"ip": ip, "old_mac": old, "new_mac": current}, "")
	unacked, _ := s.store.ListSecurityEvents(cctx, store.SecurityEventFilter{Kind: KindGatewayMACChanged, Limit: 500})
	for _, ev := range unacked {
		if ev.AckedAt == nil {
			_ = s.store.AckSecurityEvent(cctx, ev.ID, now)
		}
	}
	for k := range s.cooldown {
		if strings.HasPrefix(k, "gateway_mac_changed|") {
			delete(s.cooldown, k)
		}
	}
	s.mu.Unlock()
	return s.Status(ctx)
}

// AckEvent marks one security event acknowledged.
func (s *Service) AckEvent(ctx context.Context, id int64) error {
	now := s.now().Unix()
	return s.store.AckSecurityEvent(ctx, id, now)
}

// AckAll marks every unacknowledged security event acknowledged.
func (s *Service) AckAll(ctx context.Context) (int64, error) {
	return s.store.AckAllSecurityEvents(ctx, s.now().Unix())
}

// EventView is the JSON shape of a security event in the API (meta is a JSON
// object, acked_at is null when unacknowledged).
type EventView struct {
	ID       int64           `json:"id"`
	TS       int64           `json:"ts"`
	Kind     string          `json:"kind"`
	Severity string          `json:"severity"`
	IP       string          `json:"ip"`
	MAC      string          `json:"mac"`
	Detail   string          `json:"detail"`
	Meta     json.RawMessage `json:"meta,omitempty"`
	AckedAt  *int64          `json:"acked_at"`
}

// EventsResponse is the GET /api/security/events payload.
type EventsResponse struct {
	Events     []EventView    `json:"events"`
	Count      int            `json:"count"`
	From       int64          `json:"from"`
	To         int64          `json:"to"`
	ByKind     map[string]int `json:"by_kind"`
	BySeverity map[string]int `json:"by_severity"`
}

// Events lists security events within the given range (seconds back from
// now), optionally filtered by kind/severity.
func (s *Service) Events(ctx context.Context, rangeDur time.Duration, kind, severity string, limit int) (EventsResponse, error) {
	cctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	now := s.now().Unix()
	from := now - int64(rangeDur/time.Second)
	resp := EventsResponse{
		Events:     []EventView{},
		From:       from,
		To:         now,
		ByKind:     map[string]int{},
		BySeverity: map[string]int{},
	}
	filter := store.SecurityEventFilter{From: from, To: now + 1, Kind: kind, Severity: severity}
	rows, err := s.store.ListSecurityEvents(cctx, store.SecurityEventFilter{From: from, To: now + 1, Kind: kind, Severity: severity, Limit: limit})
	if err != nil {
		return resp, err
	}
	for _, e := range rows {
		v := EventView{
			ID: e.ID, TS: e.TS, Kind: e.Kind, Severity: e.Severity, IP: e.IP, MAC: e.MAC,
			Detail: e.Detail, AckedAt: e.AckedAt,
		}
		if strings.TrimSpace(e.Meta) != "" && json.Valid([]byte(e.Meta)) {
			v.Meta = json.RawMessage(e.Meta)
		}
		resp.Events = append(resp.Events, v)
	}
	resp.Count = len(resp.Events)
	byKind, bySev, err := s.store.SecurityEventCounts(cctx, filter)
	if err == nil {
		resp.ByKind = byKind
		resp.BySeverity = bySev
	}
	return resp, nil
}
