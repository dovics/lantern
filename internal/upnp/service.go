package upnp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/monitor"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

// CapabilitySetter is the monitor extension point (monitor.Service satisfies
// it). *Service calls it whenever the UPnP link state changes.
type CapabilitySetter interface {
	SetCapabilities(monitor.Capability)
}

// Options configures a Service.
type Options struct {
	Store  *store.Store
	Center *notify.Center
	// IGD is the router control channel. A GoupnpIGD built from the LAN
	// interface IP is used when nil.
	IGD    IGD
	Logger *slog.Logger
	// LocalIP is the LAN interface address used for SSDP when IGD is nil, and
	// the preferred local target shown as router.local_ip.
	LocalIP string
	// OnlyLocalTargets restricts AddPortMapping to targets in the local IP
	// set (default false in Options for backwards compatibility with tests;
	// config enables it by default via LANTERN_UPNP_ONLY_LOCAL_TARGETS). The
	// home Huawei modem rejects non-local targets with UPnP 402 Invalid Args.
	OnlyLocalTargets bool
	// LocalIPs overrides the set of local IPv4 addresses used to compute
	// PortMapping.Deletable. nil = detect all non-loopback IPv4 addresses of
	// the host interfaces (plus LocalIP); a non-nil slice (even empty) is used
	// as-is (tests).
	LocalIPs []string
	// ReconcileInterval is the keep-alive/reconcile/rebuild period (default 60s).
	ReconcileInterval time.Duration
	// PublicIPInterval is the public-IP poll period (default 60s; 0 disables
	// public-IP monitoring entirely).
	PublicIPInterval time.Duration
	// Capacity overrides the mapping-table capacity estimate (default 64).
	Capacity int
	// Capabilities receives upnp capability updates (may be nil).
	Capabilities CapabilitySetter
	// Now is the clock (tests); defaults to time.Now.
	Now func() time.Time
	// Notifications can be disabled in tests with DisableNotify (still logs).
	DisableNotify bool
}

// Service owns the UPnP IGD lifecycle: discovery, owned-mapping ledger,
// keep-alive/renewal, rebuild-after-loss reconciliation and public-IP
// monitoring. It is safe for concurrent use.
type Service struct {
	opts   Options
	store  *store.Store
	center *notify.Center
	igd    IGD
	log    *slog.Logger
	now    func() time.Time

	// sem serializes router operations (one SOAP conversation at a time) and
	// ctx-aware acquisition so API calls do not block forever behind a slow
	// reconcile pass.
	sem chan struct{}

	mu sync.RWMutex
	// router link / table state
	available      bool
	controlURL     string
	deviceName     string
	deviceUDN      string
	used           int
	lastSyncAt     int64
	lastError      string
	degraded       bool
	degradedReason string
	lastRebuildCnt int
	lastRebuildAt  int64
	lastQueried    time.Time // last successful enum or specific readback

	// public IP state
	pip          string
	pipSince     int64
	pipCheckedAt int64
	pipOK        bool
	pipErr       string

	// notification cooldowns
	cooldown map[string]int64
	// failCounts tracks consecutive failures per pass kind ("reconcile",
	// "public_ip") for exponential backoff.
	failCounts map[string]int
	// ownedCount caches len(ledger) for Status().
	ownedCount int
	// localIPs is the canonical set of this host's IPv4 addresses used for
	// PortMapping.Deletable and the only-local-targets check.
	localIPs map[string]bool
	// localIP is the preferred local IPv4 (Options.LocalIP when valid, else
	// the first local IPv4, else the first entry of OverrideLocalIPs).
	localIP string

	// lifecycle
	cancel      context.CancelFunc
	wg          sync.WaitGroup
	initialDone chan struct{}
	initialOnce sync.Once
}

// New builds a Service.
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.ReconcileInterval <= 0 {
		opts.ReconcileInterval = DefaultReconcileInterval
	}
	if opts.PublicIPInterval < 0 {
		opts.PublicIPInterval = DefaultPublicIPInterval
	}
	if opts.Capacity <= 0 {
		opts.Capacity = CapacityEstimate
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	igd := opts.IGD
	if igd == nil {
		g := NewGoupnpIGD(opts.LocalIP, opts.Logger)
		g.DiscoverTimeout = DefaultDiscoverTimeout
		g.SOAPTimeout = DefaultSOAPTimeout
		igd = g
	}
	localIPs := resolveLocalIPs(opts.LocalIPs, opts.LocalIP)
	return &Service{
		opts:        opts,
		store:       opts.Store,
		center:      opts.Center,
		igd:         igd,
		log:         opts.Logger,
		now:         opts.Now,
		sem:         make(chan struct{}, 1),
		cooldown:    map[string]int64{},
		initialDone: make(chan struct{}),
		localIPs:    localIPs,
		localIP:     pickLocalIP(opts.LocalIP, localIPs, opts.LocalIPs),
	}
}

// pickLocalIP chooses the preferred local IPv4 reported as router.local_ip:
// the configured LAN interface IP when valid, otherwise the first override /
// detected local IPv4.
func pickLocalIP(configured string, set map[string]bool, override []string) string {
	if n := normalizeIPv4(configured); n != "" {
		return n
	}
	if len(override) > 0 {
		for _, ip := range override {
			if n := normalizeIPv4(ip); n != "" {
				return n
			}
		}
		return ""
	}
	if ips := LocalIPv4s(); len(ips) > 0 {
		return ips[0]
	}
	for ip := range set {
		return ip
	}
	return ""
}

// SetCapabilitiesReporter registers the monitor hook after construction.
func (s *Service) SetCapabilitiesReporter(c CapabilitySetter) {
	s.mu.Lock()
	s.opts.Capabilities = c
	s.mu.Unlock()
	// Push current state immediately so /api/health is accurate right away.
	if c != nil {
		s.reportCapability(s.available, s.availableReason())
	}
}

func (s *Service) reportCapability(available bool, reason string) {
	s.mu.RLock()
	c := s.opts.Capabilities
	s.mu.RUnlock()
	if c == nil {
		return
	}
	if available {
		reason = ""
	} else if reason == "" {
		reason = "UPnP IGD 不可用"
	}
	c.SetCapabilities(monitor.Capability{Available: available, Reason: reason})
}

func (s *Service) availableReason() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.lastError != "" {
		return s.lastError
	}
	return ""
}

// acquire serializes router operations.
func (s *Service) acquire(ctx context.Context) error {
	select {
	case s.sem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) release() { <-s.sem }

// --- lifecycle ---

// Start launches the background loop: an initial discovery + startup
// reconciliation (rebuild missing owned mappings) + public-IP baseline, then
// periodic public-IP polling and mapping reconcile/keep-alive. It returns
// immediately; failures never block the main service.
func (s *Service) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.mu.Lock()
	s.cancel = cancel
	// Load persisted public-IP baseline before the first poll so a restart
	// never re-alerts on an unchanged IP.
	if s.pip == "" {
		if ip, ok, _ := s.store.GetSetting(runCtx, SettingPublicIP); ok {
			since, _, _ := s.store.GetSetting(runCtx, SettingPublicIPSince)
			s.pip = ip
			s.pipSince = parseInt64OrDefault(since, 0)
		}
	}
	s.mu.Unlock()

	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.loop(runCtx)
	}()
	return nil
}

// Stop cancels background work and waits for it to finish.
func (s *Service) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(8 * time.Second):
		s.log.Warn("upnp: stop timed out waiting for goroutines")
	}
}

// WaitInitial waits until the first startup pass (discover + reconcile +
// public-IP baseline) has finished or ctx is done. Mainly for tests.
func (s *Service) WaitInitial(ctx context.Context) error {
	select {
	case <-s.initialDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) markInitialDone() {
	s.initialOnce.Do(func() { close(s.initialDone) })
}

func (s *Service) loop(ctx context.Context) {
	reconcileDue := time.Time{}
	ipDue := time.Time{}
	reconcileFails, ipFails := 0, 0

	// Initial pass runs immediately.
	s.runReconcilePass(ctx, "startup")
	reconcileDue = s.nextDue(reconcileFails, s.opts.ReconcileInterval)
	if s.opts.PublicIPInterval > 0 {
		s.runPublicIPPass(ctx)
		reconcileFails = s.failStreak("reconcile")
		ipFails = s.failStreak("public_ip")
		ipDue = s.nextDue(ipFails, s.opts.PublicIPInterval)
	}
	s.markInitialDone()

	tick := s.tickPeriod()
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := s.now()
			if !now.Before(reconcileDue) && ctx.Err() == nil {
				s.runReconcilePass(ctx, "periodic")
				reconcileFails = s.failStreak("reconcile")
				reconcileDue = s.nextDue(reconcileFails, s.opts.ReconcileInterval)
			}
			if s.opts.PublicIPInterval > 0 && !now.Before(ipDue) && ctx.Err() == nil {
				s.runPublicIPPass(ctx)
				ipFails = s.failStreak("public_ip")
				ipDue = s.nextDue(ipFails, s.opts.PublicIPInterval)
			}
		}
	}
}

// tickPeriod is how often the loop wakes to check schedules.
func (s *Service) tickPeriod() time.Duration {
	p := s.opts.ReconcileInterval
	if s.opts.PublicIPInterval > 0 && s.opts.PublicIPInterval < p {
		p = s.opts.PublicIPInterval
	}
	p /= 2
	if p < 50*time.Millisecond {
		p = 50 * time.Millisecond
	}
	if p > 30*time.Second {
		p = 30 * time.Second
	}
	return p
}

// failStreak returns consecutive failure counts for a pass kind.
func (s *Service) failStreak(kind string) int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.failCounts[kind]
}

// nextDue applies exponential backoff: base, 2*base, 4*base ... capped at
// MaxBackoff (5 minutes) when fails > 0; base otherwise.
func (s *Service) nextDue(fails int, base time.Duration) time.Time {
	now := s.now()
	if fails <= 0 {
		return now.Add(base)
	}
	delay := base
	for i := 0; i < fails; i++ {
		delay *= 2
		if delay >= MaxBackoff {
			delay = MaxBackoff
			break
		}
	}
	if delay > MaxBackoff {
		delay = MaxBackoff
	}
	return now.Add(delay)
}

func (s *Service) runReconcilePass(ctx context.Context, reason string) {
	// For "startup" and "periodic" always rediscover so a changed control
	// port / rebooted modem is picked up; keep-alive also rebuilds lost rows.
	opCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.acquire(opCtx); err != nil {
		return
	}
	defer s.release()
	if _, err := s.discoverLocked(opCtx); err != nil {
		s.noteReconcileFail(opCtx, reason, err)
		return
	}
	if _, err := s.reconcileLocked(opCtx, reason); err != nil {
		s.noteReconcileFail(opCtx, reason, err)
	} else {
		s.setFail("reconcile", 0)
	}
}

// --- state helpers ---

// failCounts tracks consecutive failures per pass kind.
// (embedded here to keep Service fields grouped; guarded by s.mu)

func (s *Service) refreshOwnedCount(ctx context.Context) {
	rows, err := s.store.ListOwnedMappings(ctx)
	if err != nil {
		return
	}
	s.mu.Lock()
	s.ownedCount = len(rows)
	s.mu.Unlock()
}

func (s *Service) setFail(kind string, fails int) {
	s.mu.Lock()
	if s.failCounts == nil {
		s.failCounts = map[string]int{}
	}
	s.failCounts[kind] = fails
	s.mu.Unlock()
}

func (s *Service) noteReconcileFail(ctx context.Context, reason string, err error) {
	s.mu.Lock()
	s.available = false
	s.lastError = err.Error()
	if s.failCounts == nil {
		s.failCounts = map[string]int{}
	}
	s.failCounts["reconcile"]++
	s.mu.Unlock()
	s.mu.RLock()
	fails := 0
	if s.failCounts != nil {
		fails = s.failCounts["reconcile"]
	}
	s.mu.RUnlock()
	s.log.Warn("upnp: reconcile failed", "reason", reason, "err", err)
	s.reportCapability(false, err.Error())
	// Notify when the router becomes unreachable during startup or after
	// repeated failures (cooldown avoids spam).
	if reason == "startup" || fails >= 2 {
		s.notifyCooldown(ctx, "router-unreachable", NotifyCooldown, "upnp",
			"路由器 UPnP 不可用",
			fmt.Sprintf("无法连接路由器 UPnP IGD：%v；将按退避策略自动重试，期间端口映射仅展示本地台账。", err), nil)
	}
}

// noteOpFail records a router failure from an API-triggered operation without
// disturbing the reconcile backoff streak (owned by the background loop).
func (s *Service) noteOpFail(err error) {
	s.mu.Lock()
	s.available = false
	s.lastError = err.Error()
	s.mu.Unlock()
	s.reportCapability(false, err.Error())
}

// discoverLocked performs a fresh discovery (must hold sem).
func (s *Service) discoverLocked(ctx context.Context) (DeviceInfo, error) {
	if g, ok := s.igd.(*GoupnpIGD); ok {
		// Bound discovery by the configured timeout.
		dctx, cancel := context.WithTimeout(ctx, g.DiscoverTimeout)
		defer cancel()
		info, err := g.Discover(dctx)
		s.applyDiscover(info, err)
		return info, err
	}
	info, err := s.igd.Discover(ctx)
	s.applyDiscover(info, err)
	return info, err
}

func (s *Service) applyDiscover(info DeviceInfo, err error) {
	s.mu.Lock()
	if err != nil {
		s.available = false
		s.lastError = err.Error()
		s.controlURL = ""
		s.mu.Unlock()
		s.reportCapability(false, err.Error())
		return
	}
	s.available = true
	s.lastError = ""
	s.controlURL = info.ControlURL
	s.deviceName = info.FriendlyName
	s.deviceUDN = info.UDN
	s.mu.Unlock()
	s.reportCapability(true, "")
}

func (s *Service) setRouterOK(used int, now time.Time) {
	s.mu.Lock()
	wasDegraded := s.degraded
	s.available = true
	s.used = used
	s.lastSyncAt = now.Unix()
	s.lastError = ""
	s.lastQueried = now
	// Auto-recover from the read-only degraded mode once there is room.
	if used < s.opts.Capacity {
		s.degraded = false
		s.degradedReason = ""
	}
	if s.controlURL == "" {
		if info := s.igd.Info(); info.ControlURL != "" {
			s.controlURL = info.ControlURL
			s.deviceName = info.FriendlyName
			s.deviceUDN = info.UDN
		}
	}
	s.mu.Unlock()
	if wasDegraded && used < s.opts.Capacity {
		s.log.Info("upnp: mapping table has room again; leaving degraded mode", "used", used)
	}
	s.reportCapability(true, "")
}

func (s *Service) setRouterErr(err error) {
	s.mu.Lock()
	s.lastError = err.Error()
	s.mu.Unlock()
}

// --- public-IP status provider ---

// PublicIP implements monitor.StatusProvider: it returns the last known
// public IP baseline (persisted across restarts), readable without blocking
// on the router.
func (s *Service) PublicIP(ctx context.Context) (string, int64, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.pip == "" {
		return "", 0, false
	}
	return s.pip, s.pipSince, true
}

// --- notifications ---

func (s *Service) notifyCooldown(ctx context.Context, key string, cooldown time.Duration, kind, title, body string, deviceID *int64) {
	now := s.now().Unix()
	s.mu.Lock()
	if last, ok := s.cooldown[key]; ok && now-last < int64(cooldown.Seconds()) {
		s.mu.Unlock()
		return
	}
	s.cooldown[key] = now
	s.mu.Unlock()
	s.notify(ctx, kind, title, body, deviceID)
}

func (s *Service) notify(ctx context.Context, kind, title, body string, deviceID *int64) {
	if s.opts.DisableNotify || s.center == nil {
		return
	}
	// Notifications outlive the request that triggered them.
	nctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := s.center.Notify(nctx, kind, title, body, deviceID); err != nil {
		s.log.Warn("upnp: notify failed", "title", title, "err", err)
	}
}

func (s *Service) broadcast(action string, payload map[string]any) {
	if s.center == nil || s.opts.DisableNotify {
		return
	}
	p := map[string]any{"action": action}
	for k, v := range payload {
		p[k] = v
	}
	s.center.Broadcast(notify.Event{Type: notify.EventUPnP, Payload: p, At: s.now().Unix()})
}

// --- mapping builders ---

func ledgerRowsByKey(rows []store.OwnedMapping) map[string]OwnedLedgerRow {
	out := make(map[string]OwnedLedgerRow, len(rows))
	for _, r := range rows {
		out[MappingKey(r.Protocol, r.ExternalPort)] = ledgerToRow(r)
	}
	return out
}

func ledgerToRow(m store.OwnedMapping) OwnedLedgerRow {
	return OwnedLedgerRow{
		ID: m.ID, DeviceID: m.DeviceID, Protocol: m.Protocol, ExternalPort: m.ExternalPort,
		InternalPort: m.InternalPort, InternalIP: m.InternalIP,
		Description: m.Description, LeaseDuration: m.LeaseDuration,
		Enabled: m.Enabled, LastAppliedAt: m.LastAppliedAt,
		CreatedAt: m.CreatedAt, UpdatedAt: m.UpdatedAt,
	}
}

func rowToStore(r OwnedLedgerRow) store.OwnedMapping {
	return store.OwnedMapping{
		ID: r.ID, Protocol: r.Protocol, ExternalPort: r.ExternalPort,
		InternalPort: r.InternalPort, InternalIP: r.InternalIP,
		Description: r.Description, LeaseDuration: r.LeaseDuration,
		Enabled: r.Enabled, LastAppliedAt: r.LastAppliedAt,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

func (s *Service) ledger(ctx context.Context) ([]store.OwnedMapping, map[string]OwnedLedgerRow, error) {
	rows, err := s.store.ListOwnedMappings(ctx)
	if err != nil {
		return nil, nil, err
	}
	byKey := make(map[string]OwnedLedgerRow, len(rows))
	for _, r := range rows {
		byKey[MappingKey(r.Protocol, r.ExternalPort)] = ledgerToRow(r)
	}
	return rows, byKey, nil
}

// resolveLocalIPs builds the canonical local IPv4 set for Deletable.
func resolveLocalIPs(override []string, extra ...string) map[string]bool {
	out := map[string]bool{}
	if override != nil {
		for _, ip := range override {
			if n := normalizeIPv4(ip); n != "" {
				out[n] = true
			}
		}
		return out
	}
	for _, ip := range append(LocalIPv4s(), extra...) {
		if n := normalizeIPv4(ip); n != "" {
			out[n] = true
		}
	}
	return out
}

// deviceLookup returns a cached ip -> device_id resolver plus the local IP
// set used for the Deletable flag.
type deviceLookup struct {
	byIP     map[string]int64
	localIPs map[string]bool
}

// isLocalIP reports whether ip is one of this host's IPv4 addresses.
func (d deviceLookup) isLocalIP(ip string) bool {
	n := normalizeIPv4(ip)
	return n != "" && d.localIPs[n]
}

func (s *Service) loadDevices(ctx context.Context) deviceLookup {
	l := deviceLookup{byIP: map[string]int64{}, localIPs: s.localIPs}
	devs, err := s.store.ListDevices(ctx)
	if err != nil {
		return l
	}
	for _, d := range devs {
		if d.IP == "" || d.IsTailnet() {
			// Port mappings target LAN hosts; tailnet devices are not mapped.
			continue
		}
		if _, exists := l.byIP[d.IP]; !exists {
			l.byIP[d.IP] = d.ID
		}
	}
	return l
}

// toAPIMapping converts one router entry plus its ledger row into the API
// PortMapping.
func toAPIMapping(rm RouterMapping, row *OwnedLedgerRow, devices deviceLookup, now int64) PortMapping {
	owned := IsOwnedRouterMapping(rm, row)
	pm := PortMapping{
		Protocol:      rm.Protocol,
		ExternalPort:  rm.ExternalPort,
		InternalPort:  rm.InternalPort,
		InternalIP:    rm.InternalIP,
		Enabled:       rm.Enabled,
		LeaseDuration: rm.LeaseDuration,
		Name:          rm.Description,
		Description:   rm.Description,
		Owner:         typeOwnerRouter,
		Present:       true,
		Deletable:     devices.isLocalIP(rm.InternalIP),
	}
	if owned {
		pm.Owned = true
		pm.Source = SourceLantern
		pm.Name = DisplayName(rm.Description)
		if row != nil {
			pm.ID = row.ID
			pm.CreatedAt = row.CreatedAt
			pm.UpdatedAt = row.UpdatedAt
			pm.DeviceID = row.DeviceID
			if row.DeviceID == nil {
				if id, ok := devices.byIP[rm.InternalIP]; ok {
					v := id
					pm.DeviceID = &v
				}
			}
			pm.LeaseRemaining = LeaseRemaining(int64(row.LeaseDuration), row.LastAppliedAt, now)
		} else {
			pm.ID = NonOwnedID(rm.Protocol, rm.ExternalPort) // -h: prefix-owned but not yet adopted
		}
	} else {
		pm.Source = SourceUPnP
		pm.ID = NonOwnedID(rm.Protocol, rm.ExternalPort)
		if row != nil {
			// Ledger row at this key no longer matches the router entry: do
			// not claim it; keep opaque timestamps.
			pm.CreatedAt = row.CreatedAt
			pm.UpdatedAt = row.UpdatedAt
		}
		if id, ok := devices.byIP[rm.InternalIP]; ok {
			v := id
			pm.DeviceID = &v
		}
	}
	return pm
}

const typeOwnerRouter = "router"

// ledgerOnlyMapping renders an owned ledger row that is missing on the router
// (used when the router is unreachable/degraded or the row could not be
// rebuilt).
func ledgerOnlyMapping(row *OwnedLedgerRow, devices deviceLookup, now int64) PortMapping {
	pm := PortMapping{
		ID:             row.ID,
		Protocol:       row.Protocol,
		ExternalPort:   row.ExternalPort,
		InternalPort:   row.InternalPort,
		InternalIP:     row.InternalIP,
		Enabled:        row.Enabled,
		LeaseDuration:  row.LeaseDuration,
		Name:           DisplayName(row.Description),
		Description:    row.Description,
		Source:         SourceLantern,
		Owned:          true,
		Present:        false,
		Owner:          typeOwnerRouter,
		Deletable:      devices.isLocalIP(row.InternalIP),
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
		LeaseRemaining: LeaseRemaining(int64(row.LeaseDuration), row.LastAppliedAt, now),
	}
	if row.DeviceID != nil {
		pm.DeviceID = row.DeviceID
	} else if id, ok := devices.byIP[row.InternalIP]; ok {
		v := id
		pm.DeviceID = &v
	}
	return pm
}

// mergeMappings builds the complete API list from router entries and the
// ledger. Missing owned ledger rows are appended with present=false.
func mergeMappings(router []RouterMapping, ledgerRows []OwnedLedgerRow, devices deviceLookup, now int64) []PortMapping {
	byKey := make(map[string]*OwnedLedgerRow, len(ledgerRows))
	for i := range ledgerRows {
		byKey[MappingKey(ledgerRows[i].Protocol, ledgerRows[i].ExternalPort)] = &ledgerRows[i]
	}
	out := make([]PortMapping, 0, len(router)+len(ledgerRows))
	seen := map[string]bool{}
	for _, rm := range router {
		k := rm.Key()
		seen[k] = true
		out = append(out, toAPIMapping(rm, byKey[k], devices, now))
	}
	for i := range ledgerRows {
		k := MappingKey(ledgerRows[i].Protocol, ledgerRows[i].ExternalPort)
		if seen[k] {
			continue
		}
		row := ledgerRows[i]
		out = append(out, ledgerOnlyMapping(&row, devices, now))
	}
	return out
}

func (s *Service) routerStatusLocked() RouterStatus {
	return RouterStatus{
		Available:        s.available,
		Capacity:         s.opts.Capacity,
		Used:             s.used,
		ControlURL:       s.controlURL,
		Name:             s.deviceName,
		UDN:              s.deviceUDN,
		LastSyncAt:       s.lastSyncAt,
		LastError:        s.lastError,
		Degraded:         s.degraded,
		DegradedReason:   s.degradedReason,
		LocalIP:          s.localIP,
		LocalIPs:         s.localIPList(),
		OnlyLocalTargets: s.opts.OnlyLocalTargets,
	}
}

// localIPList returns the sorted local IPv4 set as a slice (never nil).
func (s *Service) localIPList() []string {
	out := make([]string, 0, len(s.localIPs))
	for ip := range s.localIPs {
		out = append(out, ip)
	}
	sort.Strings(out)
	return out
}

// allowedTargetIPs returns the IPs a mapping may target under the
// only-local-targets rule: the preferred local IP first, then the rest.
func (s *Service) allowedTargetIPs() []string {
	if s.localIP != "" {
		return []string{s.localIP}
	}
	return s.localIPList()
}

func (s *Service) isLocalTarget(ip string) bool {
	n := normalizeIPv4(ip)
	return n != "" && s.localIPs[n]
}

// RouterStatus returns the last known router link state.
func (s *Service) RouterStatus() RouterStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.routerStatusLocked()
}

// Status returns the aggregate UPnP status for /api/system and /api/upnp/status.
func (s *Service) Status() SystemStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	avail := s.available
	reason := s.lastError
	if !avail && reason == "" {
		reason = "尚未连接到路由器 UPnP IGD"
	}
	return SystemStatus{
		Available:         avail,
		Reason:            reason,
		ControlURL:        s.controlURL,
		CapacityEstimate:  s.opts.Capacity,
		Used:              s.used,
		LastSyncAt:        s.lastSyncAt,
		LastError:         s.lastError,
		PublicIP:          s.pip,
		PublicIPSince:     s.pipSince,
		PublicIPCheckedAt: s.pipCheckedAt,
		PublicIPOK:        s.pipOK,
		PublicIPError:     s.pipErr,
		OwnedCount:        s.ownedCount,
		Degraded:          s.degraded,
		DegradedReason:    s.degradedReason,
		ReconcileInterval: int(s.opts.ReconcileInterval.Seconds()),
		PublicIPInterval:  int(s.opts.PublicIPInterval.Seconds()),
		LastRebuildCount:  s.lastRebuildCnt,
		LastRebuildAt:     s.lastRebuildAt,
		LocalIP:           s.localIP,
	}
}

// --- List / Sync ---

// List enumerates the router live and merges the result with the ledger. When
// the router is unreachable it degrades to the ledger cache (router.available
// = false, router.last_error set) and still returns successfully.
func (s *Service) List(ctx context.Context) (ListResponse, error) {
	opCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.acquire(opCtx); err != nil {
		return s.degradedList(ctx, err), nil
	}
	defer s.release()

	if _, err := s.discoverLocked(opCtx); err != nil {
		s.noteOpFail(err)
		return s.degradedList(ctx, err), nil
	}
	entries, err := s.igd.List(opCtx)
	if err != nil {
		s.noteOpFail(err)
		return s.degradedList(ctx, err), nil
	}
	// Refresh link/table state; adoption and reconcile are side-effect free
	// for non-owned entries.
	s.setRouterOK(len(entries), s.now())
	_, byKey, lerr := s.ledger(ctx)
	if lerr != nil {
		return ListResponse{}, lerr
	}
	now := s.now().Unix()
	devices := s.loadDevices(ctx)
	ledgerRows := make([]OwnedLedgerRow, 0, len(byKey))
	for _, r := range byKey {
		ledgerRows = append(ledgerRows, r)
	}
	s.mu.Lock()
	s.ownedCount = len(ledgerRows)
	rs := s.routerStatusLocked()
	s.mu.Unlock()
	mappings := mergeMappings(entries, ledgerRows, devices, now)
	return ListResponse{Mappings: mappings, Count: len(mappings), Router: rs}, nil
}

// degradedList returns the ledger cache with router.available=false.
func (s *Service) degradedList(ctx context.Context, cause error) ListResponse {
	rows, _, err := s.ledger(ctx)
	if err != nil {
		rows = nil
	}
	now := s.now().Unix()
	devices := s.loadDevices(ctx)
	mappings := make([]PortMapping, 0, len(rows))
	s.mu.RLock()
	for i := range rows {
		r := ledgerToRow(rows[i])
		m := ledgerOnlyMapping(&r, devices, now)
		mappings = append(mappings, m)
	}
	rs := s.routerStatusLocked()
	rs.Available = false
	if cause != nil {
		rs.LastError = cause.Error()
	}
	if rs.Capacity == 0 {
		rs.Capacity = s.opts.Capacity
	}
	rs.Used = len(rows)
	s.mu.RUnlock()
	return ListResponse{Mappings: mappings, Count: len(mappings), Router: rs}
}

// Sync forces a fresh discovery + enumeration + reconciliation + public-IP
// check and returns the latest list/status (POST /api/port-mappings/sync).
func (s *Service) Sync(ctx context.Context) (ListResponse, error) {
	opCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := s.acquire(opCtx); err != nil {
		return ListResponse{}, &RouterError{Op: "sync", Err: err}
	}
	defer s.release()

	if _, err := s.discoverLocked(opCtx); err != nil {
		s.noteOpFail(err)
		return s.degradedList(ctx, err), nil
	}
	_, err := s.reconcileLocked(opCtx, "sync")
	if err != nil {
		// Still try to return what we know (degraded).
		resp := s.degradedList(ctx, err)
		return resp, nil
	}
	if s.opts.PublicIPInterval > 0 {
		_ = s.checkPublicIPLocked(opCtx, "sync")
	}
	s.setFail("reconcile", 0)
	// Build the list from a fresh enumeration.
	entries, lerr := s.igd.List(opCtx)
	if lerr != nil {
		s.noteReconcileFail(opCtx, "sync", lerr)
		return s.degradedList(ctx, lerr), nil
	}
	s.setRouterOK(len(entries), s.now())
	_, byKey, lerr := s.ledger(opCtx)
	if lerr != nil {
		return ListResponse{}, lerr
	}
	ledgerRows := make([]OwnedLedgerRow, 0, len(byKey))
	for _, r := range byKey {
		ledgerRows = append(ledgerRows, r)
	}
	mappings := mergeMappings(entries, ledgerRows, s.loadDevices(opCtx), s.now().Unix())
	s.mu.Lock()
	s.ownedCount = len(ledgerRows)
	rs := s.routerStatusLocked()
	s.mu.Unlock()
	return ListResponse{Mappings: mappings, Count: len(mappings), Router: rs}, nil
}

// --- reconcile ---

// adoptLocked inserts ledger rows for router mappings that carry LANtern's
// ownership prefix but are not yet in the ledger (e.g. DB was reset, or
// another instance created them). Non-prefixed entries are never adopted.
func (s *Service) adoptLocked(ctx context.Context, entries []RouterMapping, byKey map[string]OwnedLedgerRow) (int, error) {
	devices := s.loadDevices(ctx)
	now := s.now().Unix()
	adopted := 0
	for _, e := range entries {
		if !HasOwnedDescription(e.Description) {
			continue
		}
		k := e.Key()
		if _, ok := byKey[k]; ok {
			continue
		}
		var devID *int64
		if id, ok := devices.byIP[e.InternalIP]; ok {
			v := id
			devID = &v
		}
		row, err := s.store.UpsertOwnedMapping(ctx, store.OwnedMapping{
			Protocol: e.Protocol, ExternalPort: e.ExternalPort,
			InternalPort: e.InternalPort, InternalIP: e.InternalIP,
			Description: e.Description, LeaseDuration: e.LeaseDuration,
			Enabled: e.Enabled, DeviceID: devID, LastAppliedAt: now,
		})
		if err != nil {
			return adopted, err
		}
		byKey[k] = ledgerToRow(row)
		adopted++
		s.log.Info("upnp: adopted prefixed mapping into ledger", "key", k, "desc", e.Description)
	}
	if adopted > 0 {
		s.mu.Lock()
		s.ownedCount += adopted
		s.mu.Unlock()
	}
	return adopted, nil
}

// reconcileLocked enumerates the router, adopts prefixed entries, renews
// leases that are due, repairs owned entries that drifted, and rebuilds owned
// ledger rows missing from the router. Non-owned mappings are never touched.
// Must hold the semaphore.
func (s *Service) reconcileLocked(ctx context.Context, reason string) (int, error) {
	now := s.now()
	entries, err := s.igd.List(ctx)
	if err != nil {
		s.setRouterErr(err)
		return 0, err
	}
	s.setRouterOK(len(entries), now)

	ledgerRows, err := s.store.ListOwnedMappings(ctx)
	if err != nil {
		return 0, err
	}
	byKey := ledgerRowsByKey(ledgerRows)
	if _, err := s.adoptLocked(ctx, entries, byKey); err != nil {
		return 0, err
	}
	// Re-read after adoption so IDs/created_at are accurate.
	ledgerRows, err = s.store.ListOwnedMappings(ctx)
	if err != nil {
		return 0, err
	}
	rows := ledgerRows
	s.mu.Lock()
	s.ownedCount = len(rows)
	s.mu.Unlock()

	entryByKey := make(map[string]RouterMapping, len(entries))
	for _, e := range entries {
		entryByKey[e.Key()] = e
	}
	devices := s.loadDevices(ctx)
	nowUnix := now.Unix()
	rebuiltKeys := []string{}
	failedRebuilds := []string{}
	writeFailed := false
	tableFull := false

	for _, rowStore := range rows {
		row := ledgerToRow(rowStore)
		k := MappingKey(row.Protocol, row.ExternalPort)
		e, present := entryByKey[k]
		if present {
			if !IsOwnedRouterMapping(e, &row) {
				// Someone else's mapping replaced ours at this key: never touch it.
				s.notifyCooldown(ctx, "conflict:"+k, NotifyCooldown, "upnp",
					"自有映射被其他条目占用",
					fmt.Sprintf("端口 %s 当前被非 LANtern 映射占用（%s:%d，描述 %q），已跳过，不会修改该条目。",
						k, e.InternalIP, e.InternalPort, e.Description), row.DeviceID)
				continue
			}
			// Owned and present: repair drift, renew leases.
			needsApply := !LedgerMatches(e, row) || e.Enabled != row.Enabled ||
				e.LeaseDuration != row.LeaseDuration || e.Description != row.Description
			renew := false
			if row.LeaseDuration > 0 {
				period := int64(row.LeaseDuration) / 2
				if period < 1 {
					period = 1
				}
				if row.LastAppliedAt == 0 || nowUnix-row.LastAppliedAt >= period {
					renew = true
				}
			}
			if !needsApply && !renew {
				continue
			}
			if err := s.applyOwnedLocked(ctx, row); err != nil {
				if IsTableFullVendorError(err) {
					tableFull = true
					writeFailed = true
				} else if IsCode(err, CodeConflictInMapping) {
					writeFailed = true
					s.notifyCooldown(ctx, "conflict:"+k, NotifyCooldown, "upnp",
						"自有映射续期被拒绝（端口被占用）",
						fmt.Sprintf("路由器以 718 ConflictInMapping 拒绝了 %s 的续期/修复；可能被其他客户端的映射占用，已跳过，不会修改该条目。", k), row.DeviceID)
					continue
				} else {
					writeFailed = true
					s.log.Warn("upnp: renew/repair failed", "key", k, "err", err)
				}
				s.notifyCooldown(ctx, "write-fail", NotifyCooldown, "upnp",
					"端口映射续期/修复失败",
					fmt.Sprintf("自有映射 %s 写入路由器失败：%v；现有条目不受影响，稍后自动重试。", k, err), row.DeviceID)
				continue
			}
			_ = s.store.TouchOwnedMapping(ctx, row.ID, s.now().Unix())
			if needsApply {
				rebuiltKeys = append(rebuiltKeys, k)
			}
		} else {
			// Missing on the router: rebuild our own mapping (never others).
			if len(entries) >= s.opts.Capacity {
				tableFull = true
				writeFailed = true
				failedRebuilds = append(failedRebuilds, k)
				continue
			}
			if err := s.applyOwnedLocked(ctx, row); err != nil {
				writeFailed = true
				if IsTableFullVendorError(err) {
					tableFull = true
					// Verify by re-reading the enumeration (router may be full).
					entries = s.relistAfterTableFull(ctx, entries)
					failedRebuilds = append(failedRebuilds, k)
				} else {
					s.log.Warn("upnp: rebuild failed", "key", k, "err", err)
					s.notifyCooldown(ctx, "rebuild-fail", NotifyCooldown, "upnp",
						"端口映射自动重建失败",
						fmt.Sprintf("对账时重建自有映射 %s 失败：%v；稍后自动重试。", k, err), row.DeviceID)
				}
				continue
			}
			_ = s.store.TouchOwnedMapping(ctx, row.ID, s.now().Unix())
			entries = append(entries, RouterMapping{
				Protocol: row.Protocol, ExternalPort: row.ExternalPort,
				InternalPort: row.InternalPort, InternalIP: row.InternalIP,
				Description: row.Description, Enabled: row.Enabled, LeaseDuration: row.LeaseDuration,
			})
			rebuiltKeys = append(rebuiltKeys, k)
		}
	}

	// Degraded bookkeeping: table full -> read-only + keep-alive; leaving the
	// state is handled in setRouterOK once used < capacity on a later pass.
	s.mu.Lock()
	s.used = len(entries)
	wasDegraded := s.degraded
	if tableFull || writeFailed {
		s.degraded = true
		if tableFull {
			s.degradedReason = fmt.Sprintf("映射表已满（%d/%d）或写入被拒绝；降级为只读展示 + 自有映射保活", len(entries), s.opts.Capacity)
		} else {
			s.degradedReason = "写入路由器失败；降级为只读展示 + 自有映射保活"
		}
	}
	degradedNow := s.degraded
	degradedReason := s.degradedReason
	s.mu.Unlock()
	if !wasDegraded && degradedNow {
		s.broadcast("degraded", map[string]any{"used": len(entries), "capacity": s.opts.Capacity, "reason": degradedReason})
	}

	if len(failedRebuilds) > 0 {
		s.notifyCooldown(ctx, "table-full", NotifyCooldown, "upnp",
			"映射表已满，无法重建端口映射",
			fmt.Sprintf("路由器映射表已满（%d/%d），无法自动重建 %d 条自有映射（%s）；已降级为只读展示与保活，不会淘汰任何现有条目。",
				len(entries), s.opts.Capacity, len(failedRebuilds), strings.Join(failedRebuilds, ", ")), nil)
	}
	if len(rebuiltKeys) > 0 {
		s.mu.Lock()
		s.lastRebuildCnt = len(rebuiltKeys)
		s.lastRebuildAt = s.now().Unix()
		s.mu.Unlock()
		s.reportRebuild(ctx, rebuiltKeys, rows, devices, reason)
	}
	s.log.Info("upnp: reconcile done", "reason", reason, "router_entries", len(entries),
		"owned", len(rows), "rebuilt", len(rebuiltKeys), "degraded", tableFull || writeFailed)
	return len(rebuiltKeys), nil
}

// relistAfterTableFull re-reads the enumeration after an AddPortMapping 500/728
// to confirm whether the table is full, and updates the cached used count.
func (s *Service) relistAfterTableFull(ctx context.Context, entries []RouterMapping) []RouterMapping {
	if after, err := s.igd.List(ctx); err == nil {
		s.mu.Lock()
		s.used = len(after)
		s.mu.Unlock()
		return after
	}
	s.mu.Lock()
	s.used = len(entries)
	s.mu.Unlock()
	return entries
}

// applyOwnedLocked writes one ledger row to the router with AddPortMapping.
// The description is normalized to carry LANtern's ownership prefix.
func (s *Service) applyOwnedLocked(ctx context.Context, row OwnedLedgerRow) error {
	desc := row.Description
	if !HasOwnedDescription(desc) {
		desc = OwnedDescription(desc)
	}
	return s.igd.Add(ctx, RouterMapping{
		Protocol:      row.Protocol,
		ExternalPort:  row.ExternalPort,
		InternalPort:  row.InternalPort,
		InternalIP:    row.InternalIP,
		Description:   desc,
		Enabled:       row.Enabled,
		LeaseDuration: row.LeaseDuration,
	})
}

// reportRebuild emits the "已自动重建 N 条端口映射" notification and a upnp
// SSE event.
func (s *Service) reportRebuild(ctx context.Context, keys []string, rows []store.OwnedMapping, devices deviceLookup, reason string) {
	byKey := map[string]store.OwnedMapping{}
	for _, r := range rows {
		byKey[MappingKey(r.Protocol, r.ExternalPort)] = r
	}
	parts := make([]string, 0, len(keys))
	mappings := make([]PortMapping, 0, len(keys))
	now := s.now().Unix()
	for _, k := range keys {
		r := byKey[k]
		if r.ID == 0 {
			continue
		}
		row := ledgerToRow(r)
		parts = append(parts, fmt.Sprintf("%s %d → %s:%d", r.Protocol, r.ExternalPort, r.InternalIP, r.InternalPort))
		rm := RouterMapping{Protocol: r.Protocol, ExternalPort: r.ExternalPort,
			InternalPort: r.InternalPort, InternalIP: r.InternalIP, Description: r.Description,
			Enabled: r.Enabled, LeaseDuration: r.LeaseDuration}
		mappings = append(mappings, toAPIMapping(rm, &row, devices, now))
	}
	if len(parts) == 0 {
		return
	}
	title := fmt.Sprintf("已自动重建 %d 条端口映射", len(keys))
	source := ""
	if reason == "startup" {
		source = "（启动对账）"
	}
	s.notifyCooldown(ctx, "rebuild", 2*time.Minute, "upnp", title,
		strings.Join(parts, "；")+source, nil)
	s.broadcast("rebuilt", map[string]any{"count": len(keys), "mappings": mappings, "reason": reason})
}

// --- public IP ---

func (s *Service) runPublicIPPass(ctx context.Context) {
	opCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := s.acquire(opCtx); err != nil {
		return
	}
	defer s.release()
	if _, err := s.discoverLocked(opCtx); err != nil {
		s.mu.Lock()
		s.pipOK = false
		s.pipErr = err.Error()
		if s.failCounts == nil {
			s.failCounts = map[string]int{}
		}
		s.failCounts["public_ip"]++
		s.mu.Unlock()
		return
	}
	_ = s.checkPublicIPLocked(opCtx, "poll")
}

// checkPublicIPLocked reads GetExternalIPAddress and applies baseline/change
// logic. Must hold the semaphore. First baseline never alerts; a real change
// writes a public_ip notification and broadcasts the public_ip SSE event.
func (s *Service) checkPublicIPLocked(ctx context.Context, reason string) error {
	ip, err := s.igd.ExternalIP(ctx)
	if err == nil {
		ip = strings.TrimSpace(ip)
		if !isUsablePublicIP(ip) {
			err = fmt.Errorf("路由器返回了无效的公网 IP %q", ip)
		}
	}
	if err != nil {
		s.mu.Lock()
		s.pipOK = false
		s.pipErr = err.Error()
		s.pipCheckedAt = s.now().Unix()
		if s.failCounts == nil {
			s.failCounts = map[string]int{}
		}
		s.failCounts["public_ip"]++
		s.mu.Unlock()
		s.log.Warn("upnp: public IP check failed", "err", err)
		return err
	}

	now := s.now().Unix()
	s.mu.RLock()
	prev := s.pip
	since := s.pipSince
	s.mu.RUnlock()
	// Fall back to the persisted baseline if memory is empty (e.g. not Start()ed).
	if prev == "" {
		if v, ok, _ := s.store.GetSetting(ctx, SettingPublicIP); ok && v != "" {
			prev = v
			sv, _, _ := s.store.GetSetting(ctx, SettingPublicIPSince)
			since = parseInt64OrDefault(sv, 0)
		}
	}

	switch {
	case prev == "":
		// First baseline: record, never alert.
		since = now
		_ = s.store.SetSetting(ctx, SettingPublicIP, ip)
		_ = s.store.SetSetting(ctx, SettingPublicIPSince, formatInt64(since))
	case prev != ip:
		old := prev
		since = now
		_ = s.store.SetSetting(ctx, SettingPublicIP, ip)
		_ = s.store.SetSetting(ctx, SettingPublicIPSince, formatInt64(since))
		s.mu.Lock()
		s.pip = ip
		s.pipSince = since
		s.mu.Unlock()
		s.notify(ctx, "public_ip", "公网 IP 已变化",
			fmt.Sprintf("%s → %s", old, ip), nil)
		if s.center != nil && !s.opts.DisableNotify {
			s.center.Broadcast(notify.Event{
				Type: notify.EventPublicIP,
				Payload: map[string]any{
					"ip": ip, "prev_ip": old, "changed_at": now,
				},
				At: now,
			})
		}
		s.log.Info("upnp: public IP changed", "prev", old, "ip", ip)
	default:
		if since == 0 {
			since = now
			_ = s.store.SetSetting(ctx, SettingPublicIPSince, formatInt64(since))
		}
	}

	s.mu.Lock()
	s.pip = ip
	s.pipSince = since
	s.pipCheckedAt = now
	s.pipOK = true
	s.pipErr = ""
	if s.failCounts == nil {
		s.failCounts = map[string]int{}
	}
	s.failCounts["public_ip"] = 0
	s.mu.Unlock()
	return nil
}

func isUsablePublicIP(ip string) bool {
	p := net.ParseIP(ip)
	if p == nil || p.To4() == nil {
		return false
	}
	v4 := p.To4()
	if v4[0] == 0 && v4[1] == 0 && v4[2] == 0 && v4[3] == 0 {
		return false
	}
	if v4.IsUnspecified() || v4.IsLoopback() {
		return false
	}
	return true
}

// --- Create / Delete / Renew ---

// validateCreate normalizes and validates a create request.
func validateCreate(req *CreateRequest) error {
	req.Protocol = strings.ToUpper(strings.TrimSpace(req.Protocol))
	if req.Protocol == "" {
		req.Protocol = "TCP"
	}
	if req.Protocol != "TCP" && req.Protocol != "UDP" {
		return &ValidationError{Msg: "protocol 必须是 TCP 或 UDP"}
	}
	if req.ExternalPort < 1 || req.ExternalPort > 65535 {
		return &ValidationError{Msg: "external_port 必须在 1..65535 之间"}
	}
	if req.InternalPort < 1 || req.InternalPort > 65535 {
		return &ValidationError{Msg: "internal_port 必须在 1..65535 之间"}
	}
	ip := strings.TrimSpace(req.InternalIP)
	p := net.ParseIP(ip)
	if p == nil || p.To4() == nil {
		return &ValidationError{Msg: "internal_ip 必须是合法的 IPv4 地址"}
	}
	req.InternalIP = p.To4().String()
	if req.LeaseDuration < 0 {
		return &ValidationError{Msg: "lease_duration 不能为负数（0 表示永久）"}
	}
	if req.LeaseDuration > 7*24*3600 {
		return &ValidationError{Msg: "lease_duration 过大（最大 604800 秒 / 7 天）"}
	}
	req.Name = strings.TrimSpace(req.Name)
	if len(req.Name) > MaxDescriptionLen-8 {
		req.Name = truncateBytes(req.Name, MaxDescriptionLen-8)
	}
	return nil
}

// Create adds (or updates an owned) mapping on the router with full
// overwrite protection:
//   - validates the request;
//   - enumerates first and refuses new entries when the table is full (409);
//   - GetSpecific pre-check: a non-owned entry at the same (protocol,
//     external_port) is never touched unless overwrite=true;
//   - AddPortMapping, readback confirmation, ledger upsert, notification + SSE.
func (s *Service) Create(ctx context.Context, req CreateRequest) (PortMapping, error) {
	if err := validateCreate(&req); err != nil {
		return PortMapping{}, err
	}
	if req.DeviceID != nil {
		if _, err := s.store.GetDevice(ctx, *req.DeviceID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return PortMapping{}, &ValidationError{Msg: "device_id 对应的设备不存在"}
			}
			return PortMapping{}, err
		}
	}
	// Only-local-targets pre-check: refuse a non-local internal_ip locally
	// before touching the router (the home Huawei modem answers UPnP 402).
	if s.opts.OnlyLocalTargets && !s.isLocalTarget(req.InternalIP) {
		return PortMapping{}, &TargetNotAllowedError{InternalIP: req.InternalIP, AllowedIPs: s.allowedTargetIPs()}
	}

	opCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := s.acquire(opCtx); err != nil {
		return PortMapping{}, &RouterError{Op: "create", Err: err}
	}
	defer s.release()

	if _, err := s.discoverLocked(opCtx); err != nil {
		s.noteOpFail(err)
		return PortMapping{}, &RouterError{Op: "发现路由器", Err: err}
	}

	entries, err := s.igd.List(opCtx)
	if err != nil {
		s.noteOpFail(err)
		return PortMapping{}, &RouterError{Op: "枚举端口映射", Err: err}
	}
	s.setRouterOK(len(entries), s.now())
	if _, _, lerr := s.ledger(opCtx); lerr != nil {
		return PortMapping{}, lerr
	}
	// Adopt prefixed entries so ownership pre-check sees them in the ledger.
	_, byKey, _ := s.ledger(opCtx)
	if _, aerr := s.adoptLocked(opCtx, entries, byKey); aerr != nil {
		s.log.Warn("upnp: adopt during create failed", "err", aerr)
	}
	_, byKey, _ = s.ledger(opCtx)
	key := MappingKey(req.Protocol, req.ExternalPort)
	row, hasRow := byKey[key]

	// Overwrite pre-check: the enumeration (authoritative) plus a specific
	// lookup for entries it does not list. 714 means absent.
	existing, exists := s.findExisting(opCtx, entries, req.Protocol, req.ExternalPort)

	existingOwned := false
	if exists {
		var prow *OwnedLedgerRow
		if hasRow {
			r := row
			prow = &r
		}
		existingOwned = IsOwnedRouterMapping(existing, prow)
		if !existingOwned && !req.Overwrite {
			em := toAPIMapping(existing, prow, s.loadDevices(opCtx), s.now().Unix())
			return PortMapping{}, &ConflictError{Existing: em}
		}
		// Owned update at capacity is allowed; a brand-new entry at capacity is not.
		if !existingOwned && len(entries) >= s.opts.Capacity {
			s.markTableFull(opCtx, len(entries), 0)
			return PortMapping{}, ErrTableFull
		}
	} else if len(entries) >= s.opts.Capacity {
		s.markTableFull(opCtx, len(entries), 0)
		return PortMapping{}, ErrTableFull
	}

	desc := OwnedDescription(req.Name)
	if req.Name == "" && existingOwned && existing.Description != "" {
		desc = existing.Description
	}
	rm := RouterMapping{
		Protocol: req.Protocol, ExternalPort: req.ExternalPort,
		InternalPort: req.InternalPort, InternalIP: req.InternalIP,
		Description: desc, Enabled: true, LeaseDuration: req.LeaseDuration,
	}
	if err := s.igd.Add(opCtx, rm); err != nil {
		// Readback confirms the actual state: if our mapping is present with
		// the requested parameters the write took effect despite the error.
		if confirmed, _ := s.readbackConfirm(opCtx, rm); !confirmed {
			switch {
			case IsCode(err, CodeConflictInMapping):
				em := existing
				em.Protocol, em.ExternalPort = req.Protocol, req.ExternalPort
				return PortMapping{}, &ConflictError{Existing: toAPIMapping(em, nil, s.loadDevices(opCtx), s.now().Unix())}
			case IsCode(err, CodeInvalidArgs) && !s.isLocalTarget(req.InternalIP):
				detail := ""
				if ue, ok := AsUPnPError(err); ok {
					detail = ue.Desc
				}
				return PortMapping{}, &TargetNotAllowedError{
					InternalIP: req.InternalIP,
					AllowedIPs: s.allowedTargetIPs(),
					UPnPCode:   CodeInvalidArgs,
					Detail:     detail,
				}
			case IsTableFullVendorError(err) && !exists:
				after, _ := s.igd.List(opCtx)
				used := len(entries)
				if after != nil {
					used = len(after)
					entries = after
				}
				s.setRouterOK(used, s.now())
				s.markTableFull(opCtx, used, 0)
				return PortMapping{}, ErrTableFull
			default:
				return PortMapping{}, asRouterError("AddPortMapping", err)
			}
		}
	}
	// Readback confirmation (714/mismatch -> 502).
	confirmed, rbErr := s.readbackConfirm(opCtx, rm)
	if !confirmed {
		if rbErr == nil {
			rbErr = errors.New("回读结果与请求不一致")
		}
		return PortMapping{}, asRouterError("回读确认端口映射", rbErr)
	}

	// Ledger upsert.
	now := s.now().Unix()
	devID := req.DeviceID
	if devID == nil {
		if id, ok := s.loadDevices(opCtx).byIP[req.InternalIP]; ok {
			v := id
			devID = &v
		}
	}
	saved, serr := s.store.UpsertOwnedMapping(opCtx, store.OwnedMapping{
		Protocol: req.Protocol, ExternalPort: req.ExternalPort,
		InternalPort: req.InternalPort, InternalIP: req.InternalIP,
		Description: desc, LeaseDuration: req.LeaseDuration,
		Enabled: true, DeviceID: devID, LastAppliedAt: now,
	})
	if serr != nil {
		return PortMapping{}, serr
	}
	// Refresh table state after the write.
	if after, lerr := s.igd.List(opCtx); lerr == nil {
		s.setRouterOK(len(after), s.now())
	}

	savedRow := ledgerToRow(saved)
	_, byKeyAfter, _ := s.ledger(opCtx)
	if r, ok := byKeyAfter[key]; ok {
		savedRow = r
	}
	pm := toAPIMapping(rm, &savedRow, s.loadDevices(opCtx), now)
	pm.Source = SourceLantern
	pm.Owned = true
	pm.Present = true

	action := "created"
	title := "端口映射已创建"
	body := fmt.Sprintf("%s %d → %s:%d（租约 %ds）",
		req.Protocol, req.ExternalPort, req.InternalIP, req.InternalPort, req.LeaseDuration)
	switch {
	case exists && existingOwned:
		action = "updated"
		title = "端口映射已更新"
	case exists && !existingOwned:
		action = "overwritten"
		title = "已覆盖非 LANtern 端口映射"
		body = fmt.Sprintf("%s %d 原有映射（%s:%d，描述 %q）已被覆盖为 %s:%d（描述 %q）",
			req.Protocol, req.ExternalPort, existing.InternalIP, existing.InternalPort,
			existing.Description, req.InternalIP, req.InternalPort, desc)
	}
	s.notify(opCtx, "upnp", title, body, devID)
	s.broadcast(action, map[string]any{"mapping": pm})
	s.refreshOwnedCount(opCtx)
	return pm, nil
}

// findExisting resolves the current router entry at (protocol, external_port)
// using the enumeration as the authoritative view. Empirically the home
// Huawei modem's GetSpecificPortMappingEntry returns 714 for entries whose
// internal client is not the caller (e.g. Tailscale on .100/.115/.18), even
// though they exist in the enumeration, so GetSpecific is only used as a
// secondary probe when the enumeration does not list the key.
func (s *Service) findExisting(ctx context.Context, entries []RouterMapping, protocol string, externalPort int) (RouterMapping, bool) {
	key := MappingKey(protocol, externalPort)
	for _, e := range entries {
		if e.Key() == key {
			return e, true
		}
	}
	got, err := s.igd.GetSpecific(ctx, protocol, externalPort)
	if err == nil {
		return got, true
	}
	return RouterMapping{}, false
}

// readbackConfirm re-reads the mapping and checks that it matches rm. The
// enumeration is authoritative (GetSpecific is unreliable for foreign entries
// on the home modem); GetSpecific is only consulted if the enumeration lacks
// the key.
func (s *Service) readbackConfirm(ctx context.Context, rm RouterMapping) (bool, error) {
	entries, lerr := s.igd.List(ctx)
	if lerr != nil {
		return false, lerr
	}
	for _, e := range entries {
		if e.Key() == rm.Key() {
			return e.InternalIP == rm.InternalIP && e.InternalPort == rm.InternalPort &&
				e.Description == rm.Description && e.LeaseDuration == rm.LeaseDuration &&
				e.Enabled == rm.Enabled, nil
		}
	}
	got, err := s.igd.GetSpecific(ctx, rm.Protocol, rm.ExternalPort)
	if err == nil {
		return got.InternalIP == rm.InternalIP && got.InternalPort == rm.InternalPort &&
			got.Enabled == rm.Enabled && got.Protocol == rm.Protocol &&
			got.Description == rm.Description && got.LeaseDuration == rm.LeaseDuration, nil
	}
	if IsNoSuchEntry(err) {
		return false, ErrMappingNotFound
	}
	if _, ok := AsUPnPError(err); ok {
		return false, ErrMappingNotFound
	}
	return false, err
}

// markTableFull enters the read-only degraded mode and warns the user.
func (s *Service) markTableFull(ctx context.Context, used, _ int) {
	s.mu.Lock()
	wasDegraded := s.degraded
	s.degraded = true
	s.used = used
	s.degradedReason = fmt.Sprintf("映射表已满（%d/%d）；已降级为只读展示 + 自有映射保活，不会自动淘汰任何条目", used, s.opts.Capacity)
	reason := s.degradedReason
	s.mu.Unlock()
	if !wasDegraded {
		s.broadcast("degraded", map[string]any{"used": used, "capacity": s.opts.Capacity, "reason": reason})
	}
	s.notifyCooldown(ctx, "table-full", NotifyCooldown, "upnp",
		"端口映射表已满",
		fmt.Sprintf("路由器映射表已满（%d/%d），无法新增映射；已降级为只读展示 + 自有映射保活，不会淘汰现有条目（Tailscale / ZeroTier 等不受影响）。", used, s.opts.Capacity), nil)
}

// Delete removes a mapping. ID > 0 selects a ledger row (owned); ID < 0 or
// protocol+external_port query parameters select a router mapping. Deleting a
// mapping that LANtern does not own requires Force=true.
func (s *Service) Delete(ctx context.Context, req DeleteRequest) error {
	req.Protocol = strings.ToUpper(strings.TrimSpace(req.Protocol))
	byKeyQuery := req.Protocol != "" || req.ExternalPort != 0
	if byKeyQuery {
		if (req.Protocol != "TCP" && req.Protocol != "UDP") || req.ExternalPort < 1 || req.ExternalPort > 65535 {
			return &ValidationError{Msg: "protocol 必须是 TCP 或 UDP，external_port 必须在 1..65535 之间"}
		}
	}
	if req.ID == 0 && !byKeyQuery {
		return &ValidationError{Msg: "需要提供映射 id，或 protocol + external_port 查询参数"}
	}
	if req.ID < 0 {
		// Synthesized non-owned id: decodes to (protocol, external_port). A
		// query pair, if given, must agree with it.
		proto, port, ok := DecodeNonOwnedID(req.ID)
		if !ok {
			return &ValidationError{Msg: "无效的映射 id"}
		}
		if !byKeyQuery {
			req.Protocol, req.ExternalPort = proto, port
			byKeyQuery = true
		} else if req.Protocol != proto || req.ExternalPort != port {
			return &ValidationError{Msg: "id 与 protocol/external_port 不一致"}
		}
	}

	opCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	if err := s.acquire(opCtx); err != nil {
		return &RouterError{Op: "delete", Err: err}
	}
	defer s.release()

	var row *OwnedLedgerRow
	if req.ID > 0 {
		m, err := s.store.GetOwnedMapping(opCtx, req.ID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return ErrMappingNotFound
			}
			return err
		}
		r := ledgerToRow(m)
		row = &r
		if !byKeyQuery {
			req.Protocol = m.Protocol
			req.ExternalPort = m.ExternalPort
		} else if req.Protocol != m.Protocol || req.ExternalPort != m.ExternalPort {
			return &ValidationError{Msg: "id 与 protocol/external_port 不一致"}
		}
	}
	if row == nil {
		if m, ok, err := s.store.GetOwnedMappingByKey(opCtx, req.Protocol, req.ExternalPort); err != nil {
			return err
		} else if ok {
			r := ledgerToRow(m)
			row = &r
		}
	}

	if _, err := s.discoverLocked(opCtx); err != nil {
		s.noteOpFail(err)
		return &RouterError{Op: "发现路由器", Err: err}
	}
	entries, lerr := s.igd.List(opCtx)
	if lerr != nil {
		s.noteOpFail(lerr)
		return asRouterError("枚举端口映射", lerr)
	}
	s.setRouterOK(len(entries), s.now())
	existing, exists := s.findExisting(opCtx, entries, req.Protocol, req.ExternalPort)
	if !exists {
		// Already gone on the router: clean up the ledger row if any (idempotent).
		if row != nil {
			if err := s.store.DeleteOwnedMapping(opCtx, row.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			s.refreshOwnedCount(opCtx)
			s.notify(opCtx, "upnp", "端口映射已清理",
				fmt.Sprintf("%s %d 在路由器上已不存在，已从台账移除", req.Protocol, req.ExternalPort), row.DeviceID)
			s.broadcast("deleted", map[string]any{"protocol": req.Protocol, "external_port": req.ExternalPort})
			return nil
		}
		return ErrMappingNotFound
	}

	owned := IsOwnedRouterMapping(existing, row)
	if !owned && !req.Force {
		em := toAPIMapping(existing, row, s.loadDevices(opCtx), s.now().Unix())
		return &NotOwnedError{Existing: em}
	}
	// Issue DeletePortMapping, then ALWAYS re-enumerate: on the home Huawei
	// modem DeletePortMapping returns 714 (NoSuchEntryInArray) for entries
	// whose internal client is not this host while the entry stays in the
	// table, so a 714 alone must not be reported as success. Some firmwares
	// also report success without removing the entry.
	delErr := s.igd.Delete(opCtx, req.Protocol, req.ExternalPort)
	after, lerr := s.igd.List(opCtx)
	if lerr != nil {
		if delErr != nil && !IsNoSuchEntry(delErr) {
			return asRouterError("删除端口映射", delErr)
		}
		s.noteOpFail(lerr)
		return asRouterError("回读确认删除结果", lerr)
	}
	s.setRouterOK(len(after), s.now())
	if still, present := findEntry(after, req.Protocol, req.ExternalPort); present {
		em := toAPIMapping(still, row, s.loadDevices(opCtx), s.now().Unix())
		rej := &DeleteRejectedError{Existing: em}
		if ue, ok := AsUPnPError(delErr); ok {
			rej.UPnPCode = ue.Code
			rej.Detail = ue.Desc
		} else if delErr != nil && delErr != ErrNoGateway {
			rej.Detail = delErr.Error()
		}
		s.log.Warn("upnp: delete not effective; entry still on router",
			"key", MappingKey(req.Protocol, req.ExternalPort), "owned", owned,
			"deletable", em.Deletable, "delete_err", delErr)
		return rej
	}
	// Confirmed gone: clean up the ledger row (if any), notify and broadcast.
	if row != nil {
		if err := s.store.DeleteOwnedMapping(opCtx, row.ID); err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	s.refreshOwnedCount(opCtx)

	title := "端口映射已删除"
	body := fmt.Sprintf("%s %d → %s:%d", req.Protocol, req.ExternalPort, existing.InternalIP, existing.InternalPort)
	if !owned {
		title = "已强制删除非 LANtern 端口映射"
		body = fmt.Sprintf("%s %d（原描述 %q，目标 %s:%d）", req.Protocol, req.ExternalPort,
			existing.Description, existing.InternalIP, existing.InternalPort)
	}
	var devID *int64
	if row != nil {
		devID = row.DeviceID
	}
	s.notify(opCtx, "upnp", title, body, devID)
	s.broadcast("deleted", map[string]any{
		"protocol": req.Protocol, "external_port": req.ExternalPort,
		"owned": owned, "force": !owned && req.Force,
	})
	return nil
}

// findEntry looks up (protocol, external_port) in an enumeration snapshot.
func findEntry(entries []RouterMapping, protocol string, externalPort int) (RouterMapping, bool) {
	key := MappingKey(protocol, externalPort)
	for _, e := range entries {
		if e.Key() == key {
			return e, true
		}
	}
	return RouterMapping{}, false
}

// Renew re-applies an owned mapping immediately (resets its lease).
func (s *Service) Renew(ctx context.Context, id int64) (PortMapping, error) {
	if id <= 0 {
		return PortMapping{}, &ValidationError{Msg: "需要提供正数的映射 id"}
	}
	opCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := s.acquire(opCtx); err != nil {
		return PortMapping{}, &RouterError{Op: "renew", Err: err}
	}
	defer s.release()
	m, err := s.store.GetOwnedMapping(opCtx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return PortMapping{}, ErrMappingNotFound
		}
		return PortMapping{}, err
	}
	row := ledgerToRow(m)
	if s.opts.OnlyLocalTargets && !s.isLocalTarget(row.InternalIP) {
		return PortMapping{}, &TargetNotAllowedError{InternalIP: row.InternalIP, AllowedIPs: s.allowedTargetIPs()}
	}
	if _, err := s.discoverLocked(opCtx); err != nil {
		return PortMapping{}, &RouterError{Op: "发现路由器", Err: err}
	}
	if err := s.applyOwnedLocked(opCtx, row); err != nil {
		if IsTableFullVendorError(err) {
			return PortMapping{}, ErrTableFull
		}
		if IsCode(err, CodeInvalidArgs) && !s.isLocalTarget(row.InternalIP) {
			detail := ""
			if ue, ok := AsUPnPError(err); ok {
				detail = ue.Desc
			}
			return PortMapping{}, &TargetNotAllowedError{InternalIP: row.InternalIP, AllowedIPs: s.allowedTargetIPs(), UPnPCode: CodeInvalidArgs, Detail: detail}
		}
		return PortMapping{}, asRouterError("AddPortMapping", err)
	}
	now := s.now().Unix()
	_ = s.store.TouchOwnedMapping(opCtx, row.ID, now)
	row.LastAppliedAt = now
	rm := RouterMapping{Protocol: row.Protocol, ExternalPort: row.ExternalPort,
		InternalPort: row.InternalPort, InternalIP: row.InternalIP, Description: row.Description,
		Enabled: row.Enabled, LeaseDuration: row.LeaseDuration}
	return toAPIMapping(rm, &row, s.loadDevices(opCtx), now), nil
}

// --- small helpers ---

func parseInt64OrDefault(s string, def int64) int64 {
	var n int64
	if s == "" {
		return def
	}
	neg := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 && c == '-' {
			neg = true
			continue
		}
		if c < '0' || c > '9' {
			return def
		}
		n = n*10 + int64(c-'0')
	}
	if neg {
		n = -n
	}
	return n
}

func formatInt64(n int64) string {
	if n == 0 {
		return "0"
	}
	return fmt.Sprintf("%d", n)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
