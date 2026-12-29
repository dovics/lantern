// Package monitor owns the liveness probe scheduler, discovery pipeline,
// online history, new-device alerting and network status summary.
//
// It is deliberately decoupled from UPnP: public IP information is exposed
// through a StatusProvider hook (see SetStatusProvider) so the UPnP worker can
// plug in without touching the discovery/probe code here.
package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// ErrDegraded is returned when an operation requiring raw sockets (ARP scan,
// ICMP) is attempted while LANtern runs in degraded mode.
var ErrDegraded = errors.New("monitor: running in degraded mode (missing raw socket capability)")

// ErrScanRunning is returned when a scan is requested while another scan is
// already in progress.
var ErrScanRunning = errors.New("monitor: scan already running")

// Scan trigger values reported in ScanState.Trigger / /api/scan/status and
// in the SSE scan event payload.
const (
	// ScanTriggerStartup is the first full scan after process start; it runs
	// under the new-device alert baseline.
	ScanTriggerStartup = "startup"
	// ScanTriggerManual is a scan requested through POST /api/scan.
	ScanTriggerManual = "manual"
	// ScanTriggerScheduled is a periodic full scan started by the scheduler
	// (LANTERN_SCAN_INTERVAL). It is never suppressed by the startup baseline
	// and new devices alert normally.
	ScanTriggerScheduled = "scheduled"
)

// Options configures the monitor.
type Options struct {
	Store         *store.Store
	Center        *notify.Center
	Logger        *slog.Logger
	Iface         scanner.InterfaceInfo
	ProbeInterval time.Duration
	ProbeTimeout  time.Duration
	TCPProbePorts []int
	ScanWindow    time.Duration
	// DisableActive disables ARP/ICMP use entirely (tests / forced degraded
	// mode via LANTERN_DEGRADED=1).
	DisableActive bool
	// SkipFirstScan makes the monitor skip the automatic startup scan (tests).
	SkipFirstScan bool
	// ScanInterval is the periodic full discovery scan period
	// (LANTERN_SCAN_INTERVAL, default 1h set by config). Zero (or negative)
	// disables the periodic scan. The first tick fires one interval after the
	// startup scan/baseline finishes.
	ScanInterval time.Duration
	// FastProbeInterval is the adaptive short-interval probe period for
	// devices that recently went offline (LANTERN_FAST_PROBE_INTERVAL,
	// default 5s). Zero disables the fast probe loop.
	FastProbeInterval time.Duration
	// RecentOfflineWindow is how long after going offline a device stays
	// eligible for fast probing (LANTERN_RECENT_OFFLINE_WINDOW, default 5m).
	// Zero disables fast probing.
	RecentOfflineWindow time.Duration
	// BaselineHold keeps the new-device alert baseline active for this long
	// after the startup scan finishes, so late replies to the first discovery
	// round after a restart do not raise false "new device" alerts. Default 15s.
	BaselineHold time.Duration
	// Tailnet, when non-nil, enables Tailscale tailnet node discovery by
	// reading tailscaled's LocalAPI status. Nil disables tailnet sync (tests).
	Tailnet TailnetStatuser
	// TailnetWatch, when non-nil (and Tailnet is set), enables the real-time
	// watch-ipn-bus stream alongside the periodic poll. Usually the same
	// *tailnet.Client as Tailnet. Nil keeps polling only.
	TailnetWatch TailnetWatcher
	// TailnetRefresh is the tailnet status sync period (default 60s). A zero
	// value uses the default; only Start's tailnetLoop uses it.
	TailnetRefresh time.Duration
	// TailnetWatchBackoffMin / Max bound the watch reconnect backoff (tests);
	// zero uses 1s / 30s.
	TailnetWatchBackoffMin time.Duration
	TailnetWatchBackoffMax time.Duration
	// SelfRefresh is the LAN self row ("本机") reconciliation period (default
	// 30s). It runs independently of Tailscale availability.
	SelfRefresh time.Duration
	// FingerprintPorts are extra TCP ports added to the default fingerprint
	// port list for every discovery scan / quick rescan (from
	// LANTERN_FINGERPRINT_PORTS). The store setting "fingerprint_ports" is
	// merged on top and read before each scan, so changes apply immediately.
	FingerprintPorts []int
	// TailnetProbePorts overrides the small safe port list used for manual
	// tailnet rescans (tests). Empty uses DefaultTailnetProbePorts.
	TailnetProbePorts []int
	// Security, when non-nil, receives passive observations (neighbor table
	// entries and IP↔MAC pairs from ARP/multicast/probe paths) for Phase 3
	// ARP security detection. It never sends packets.
	Security SecurityObserver
	// TailnetDisabled, when true, disables tailnet sync and reports the
	// capability as unavailable with TailnetDisabledReason even if Tailnet is
	// set (LANTERN_TAILSCALE=off).
	TailnetDisabled       bool
	TailnetDisabledReason string
}

// ScanState describes the current/last discovery scan.
type ScanState struct {
	Running        bool       `json:"running"`
	ScanID         int64      `json:"scan_id"`
	Phase          string     `json:"phase,omitempty"` // neighbor|arp|mdns|ssdp|tailscale|classify|done
	Trigger        string     `json:"trigger"`         // startup|manual|scheduled
	StartedAt      *time.Time `json:"started_at,omitempty"`
	FinishedAt     *time.Time `json:"finished_at,omitempty"`
	LastScanAt     *time.Time `json:"last_scan_at,omitempty"`
	LastDurationMS int64      `json:"last_duration_ms,omitempty"`
	LastFound      int        `json:"last_found"`
	LastNew        int        `json:"last_new"`
	LastError      string     `json:"last_error,omitempty"`
}

// ScanStatus is the response of GET /api/scan/status.
type ScanStatus struct {
	Running          bool       `json:"running"`
	ScanID           int64      `json:"scan_id,omitempty"`
	Phase            string     `json:"phase,omitempty"`
	Trigger          string     `json:"trigger,omitempty"`
	StartedAt        *time.Time `json:"started_at,omitempty"`
	FinishedAt       *time.Time `json:"finished_at,omitempty"`
	LastScanAt       *time.Time `json:"last_scan_at,omitempty"`
	LastDurationMS   int64      `json:"last_duration_ms,omitempty"`
	LastFound        int        `json:"last_found"`
	LastNew          int        `json:"last_new"`
	LastError        string     `json:"last_error,omitempty"`
	NextProbeAt      *time.Time `json:"next_probe_at,omitempty"`
	ProbeIntervalSec int64      `json:"probe_interval_sec"`
	// ScanIntervalSec is the periodic full scan period in seconds (0 = off).
	ScanIntervalSec int64 `json:"scan_interval_sec"`
	// FastProbeIntervalSec is the short probe interval for recently offline
	// devices in seconds (0 = disabled).
	FastProbeIntervalSec int64 `json:"fast_probe_interval_sec"`
	// RecentOfflineWindowSec is how long a just-offline device stays eligible
	// for fast probing, in seconds (0 = fast probing disabled).
	RecentOfflineWindowSec int64 `json:"recent_offline_window_sec"`
	// FastProbeEnabled is true when both fast probe knobs are non-zero.
	FastProbeEnabled bool `json:"fast_probe_enabled"`
	// NextScanAt is the next scheduled periodic scan time, when enabled and
	// the startup scan/baseline has finished.
	NextScanAt *time.Time `json:"next_scan_at,omitempty"`
}

// NetworkStatus is the public-facing summary shown in the top bar. PublicIP
// fields are filled by the optional StatusProvider (UPnP worker).
type NetworkStatus struct {
	PublicIP      string    `json:"public_ip"`
	PublicIPSince int64     `json:"public_ip_since,omitempty"`
	Online        bool      `json:"online"`
	CheckedAt     time.Time `json:"checked_at"`
}

// StatusProvider supplies public-IP info from another subsystem (UPnP). The
// UPnP worker can implement this and register it with SetStatusProvider.
type StatusProvider interface {
	PublicIP(ctx context.Context) (ip string, since int64, ok bool)
}

// SecurityObserver receives passive IP↔MAC observations for ARP security
// detection (satisfied by *security.Service).
type SecurityObserver interface {
	ObserveNeighbors(entries []scanner.NeighborEntry)
	ObserveIPMAC(ip, mac, source string)
}

// Monitor schedules discovery and probes and emits online/offline transitions.
type Monitor interface {
	Start(ctx context.Context) error
	Status() NetworkStatus
}

// Service is the concrete monitor implementation.
type Service struct {
	opts Options
	log  *slog.Logger

	neighbor *scanner.NeighborTable
	arp      *scanner.ARPScanner
	icmp     *scanner.ICMPProber
	tcp      *scanner.TCPProber
	multi    *scanner.MultiProber
	mdns     *scanner.MDNS
	ssdp     *scanner.SSDP
	wol      *scanner.WOLSender
	fp       *scanner.Fingerprinter
	rdns     *scanner.ReverseDNSResolver

	capsMu sync.RWMutex
	caps   Capabilities

	tracker *Tracker
	policy  *AlertPolicy

	scanMu  sync.Mutex
	scan    ScanState
	scanSeq int64
	scanCh  chan struct{} // buffered(1): pending manual scan request
	// scanFn runs one discovery scan; overridable in tests. Defaults to runScan.
	scanFn func(ctx context.Context, trigger string) (scanResult, error)
	// startupDone is closed once the startup scan and its baseline hold have
	// finished (or immediately when SkipFirstScan is set). The periodic scan
	// loop waits on it before starting its ticker.
	startupDone chan struct{}

	nextScanMu sync.Mutex
	nextScanAt time.Time

	// probeLoop bookkeeping
	nextProbeMu sync.Mutex
	nextProbeAt time.Time
	lastRound   time.Time
	rounds      uint64

	statusMu   sync.RWMutex
	statusProv StatusProvider

	// tailnet discovery state (Tailscale LocalAPI).
	tailnet             TailnetStatuser
	tailnetWatcher      TailnetWatcher
	tailnetRefresh      time.Duration
	tailnetSyncMu       sync.Mutex
	tailnetBaselineDone bool
	tailnetMu           sync.RWMutex
	tailnetStatus       TailscaleStatus
	tailnetWatchHealthy bool

	// discoveredAtomic is a short-lived set of IPs seen in the current scan
	// so passive multicast and neighbor observations new during the baseline
	// window are recorded consistently.
	cancel context.CancelFunc
	wg     sync.WaitGroup

	ingestMu  sync.Mutex
	pendingMu sync.Mutex
	pending   map[string]pendingHint

	// rescan tracks the single in-flight manual service rescan
	// (POST /api/services/rescan).
	rescan rescanState

	// Real-time presence detection: neighbor event watch + passive ARP
	// sniffer feed a bounded queue processed off the watcher goroutines.
	realtimeCh   chan realtimeEvidence
	sniffLimiter *scanner.PresenceRateLimiter
	neighLimiter *scanner.PresenceRateLimiter
	inflightMu   sync.Mutex
	inflight     map[int64]bool
	hintMu       sync.Mutex
	hintKeys     map[string]time.Time
	// fastProbeFn overrides the per-device probe used by the fast probe loop
	// (tests). Nil uses the real MultiProber + ARP fallback.
	fastProbeFn func(ctx context.Context, d scanner.Device) scanner.ProbeResult
}

// New constructs the monitor and runs the capability self-check. It does not
// start goroutines; call Start for that.
func New(opts Options) (*Service, error) {
	if opts.Store == nil {
		return nil, errors.New("monitor: store is required")
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.ProbeInterval <= 0 {
		opts.ProbeInterval = 45 * time.Second
	}
	if opts.ProbeTimeout <= 0 {
		opts.ProbeTimeout = time.Second
	}
	if opts.ScanWindow <= 0 {
		opts.ScanWindow = 3 * time.Second
	}
	if len(opts.TCPProbePorts) == 0 {
		opts.TCPProbePorts = scanner.DefaultTCPProbePorts
	}
	if opts.BaselineHold <= 0 {
		opts.BaselineHold = 15 * time.Second
	}
	if opts.TailnetRefresh <= 0 {
		opts.TailnetRefresh = defaultTailnetRefresh
	}
	s := &Service{
		opts:         opts,
		log:          opts.Logger,
		neighbor:     scanner.NewNeighborTable(),
		arp:          scanner.NewARPScanner(opts.Iface),
		icmp:         scanner.NewICMPProber(),
		tcp:          scanner.NewTCPProber(opts.TCPProbePorts),
		mdns:         scanner.NewMDNS(opts.Iface),
		ssdp:         scanner.NewSSDP(opts.Iface),
		wol:          scanner.NewWOLSender(opts.Iface),
		fp:           scanner.NewFingerprinter(),
		tracker:      NewTracker(TrackerConfig{OfflineThreshold: 2, Grace: 3 * opts.ProbeInterval}),
		policy:       NewAlertPolicy(),
		scanCh:       make(chan struct{}, 1),
		realtimeCh:   make(chan realtimeEvidence, 256),
		sniffLimiter: scanner.NewPresenceRateLimiter(5 * time.Second),
		neighLimiter: scanner.NewPresenceRateLimiter(5 * time.Second),
		inflight:     map[int64]bool{},
	}
	s.scanFn = s.runScan
	done := make(chan struct{})
	close(done)
	s.startupDone = done
	s.tailnetRefresh = opts.TailnetRefresh
	if opts.TailnetDisabled {
		s.tailnet = nil
		reason := opts.TailnetDisabledReason
		if reason == "" {
			reason = "Tailscale 已禁用"
		}
		s.tailnetStatus = TailscaleStatus{
			Available: false, Reason: reason,
			RefreshIntervalSec: int64(s.tailnetRefresh / time.Second),
		}
	} else {
		s.tailnet = opts.Tailnet
		if s.tailnet != nil {
			s.tailnetWatcher = opts.TailnetWatch
		}
	}
	s.icmp.Timeout = opts.ProbeTimeout
	s.tcp.Timeout = opts.ProbeTimeout
	s.multi = &scanner.MultiProber{ICMP: s.icmp, TCP: s.tcp}
	if opts.DisableActive {
		s.multi = &scanner.MultiProber{TCP: s.tcp}
	}
	servers := []string{}
	if opts.Iface.Gateway != "" {
		servers = append(servers, opts.Iface.Gateway)
	}
	s.rdns = &scanner.ReverseDNSResolver{Servers: servers, Timeout: 500 * time.Millisecond, UseSystem: true}
	logf := func(format string, args ...any) { s.log.Debug("mdns: "+format, args...) }
	s.mdns.Logf = logf
	s.ssdp.Logf = logf
	return s, nil
}

// checkCapabilities probes every primitive once at startup. Failures do not
// abort startup: LANtern enters degraded mode and reports the reasons.
func (s *Service) checkCapabilities() Capabilities {
	caps := Capabilities{}
	if s.opts.DisableActive {
		caps.ARP = Capability{Available: false, Reason: "主动探测已通过配置禁用"}
		caps.ICMP = Capability{Available: false, Reason: "主动探测已通过配置禁用"}
	} else {
		if err := s.arp.CheckCapability(); err != nil {
			caps.ARP = Capability{Available: false, Reason: err.Error()}
		} else {
			caps.ARP = Capability{Available: true}
		}
		if err := s.icmp.CheckCapability(); err != nil {
			caps.ICMP = Capability{Available: false, Reason: err.Error()}
		} else {
			caps.ICMP = Capability{Available: true}
		}
	}
	if _, err := s.neighbor.Read(s.opts.Iface.Name); err != nil {
		caps.Neighbor = Capability{Available: false, Reason: err.Error()}
	} else {
		caps.Neighbor = Capability{Available: true}
	}
	if err := s.mdns.Start(); err != nil {
		caps.MDNS = Capability{Available: false, Reason: err.Error()}
	} else {
		caps.MDNS = Capability{Available: true}
	}
	if err := s.ssdp.Start(); err != nil {
		caps.SSDP = Capability{Available: false, Reason: err.Error()}
	} else {
		caps.SSDP = Capability{Available: true}
	}
	caps.TCPProbe = Capability{Available: true}
	// UPnP capability is owned by the UPnP worker; default to "not yet checked".
	caps.UPnP = Capability{Available: false, Reason: "upnp 尚未初始化"}
	// Tailscale is optional: unavailable never degrades the core capabilities.
	if s.opts.TailnetDisabled {
		caps.Tailscale = TailscaleCapability{Available: false, Reason: s.opts.TailnetDisabledReason}
	} else if s.tailnet == nil {
		caps.Tailscale = TailscaleCapability{Available: false, Reason: "tailscale 未配置"}
	} else {
		caps.Tailscale = TailscaleCapability{Available: false, Reason: "tailscale 尚未同步"}
	}
	caps.RawSocket = caps.ARP.Available || caps.ICMP.Available
	reasons := []string{}
	for _, c := range []struct {
		name string
		cap  Capability
	}{
		{"arp", caps.ARP}, {"icmp", caps.ICMP}, {"neighbor", caps.Neighbor},
		{"mdns", caps.MDNS}, {"ssdp", caps.SSDP},
	} {
		if !c.cap.Available {
			reasons = append(reasons, c.name+": "+c.cap.Reason)
		}
	}
	if !caps.RawSocket {
		caps.Degraded = true
	}
	// Degraded specifically means active probing is unavailable; missing
	// neighbor/mdns/ssdp is reported but does not block discovery.
	caps.Reasons = reasons
	s.capsMu.Lock()
	s.caps = caps
	s.capsMu.Unlock()
	return caps
}

// Capabilities returns the self-check result.
func (s *Service) Capabilities() Capabilities {
	s.capsMu.RLock()
	defer s.capsMu.RUnlock()
	return s.caps
}

// SetCapabilities lets the UPnP worker update its capability flag.
func (s *Service) SetCapabilities(upnp Capability) {
	s.capsMu.Lock()
	s.caps.UPnP = upnp
	reasons := []string{}
	for _, c := range []struct {
		name string
		cap  Capability
	}{
		{"arp", s.caps.ARP}, {"icmp", s.caps.ICMP}, {"neighbor", s.caps.Neighbor},
		{"mdns", s.caps.MDNS}, {"ssdp", s.caps.SSDP}, {"upnp", s.caps.UPnP},
	} {
		if !c.cap.Available {
			reasons = append(reasons, c.name+": "+c.cap.Reason)
		}
	}
	s.caps.Reasons = reasons
	s.capsMu.Unlock()
}

// SetStatusProvider registers the public-IP provider (UPnP worker).
func (s *Service) SetStatusProvider(p StatusProvider) {
	s.statusMu.Lock()
	s.statusProv = p
	s.statusMu.Unlock()
}

// Status returns the network status summary including the public IP when a
// provider is registered.
func (s *Service) Status() NetworkStatus {
	st := NetworkStatus{Online: true, CheckedAt: time.Now()}
	s.statusMu.RLock()
	p := s.statusProv
	s.statusMu.RUnlock()
	if p != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		if ip, since, ok := p.PublicIP(ctx); ok {
			st.PublicIP = ip
			st.PublicIPSince = since
		}
		cancel()
	}
	return st
}

// Interface returns the LAN interface info.
func (s *Service) Interface() scanner.InterfaceInfo { return s.opts.Iface }

// WOLSender returns the Wake-on-LAN sender (for the API).
func (s *Service) WOLSender() *scanner.WOLSender { return s.wol }

// Degraded reports whether active probing is unavailable.
func (s *Service) Degraded() bool { return s.Capabilities().Degraded }

// ForgetDevice clears the in-process new-device alert memory for a MAC (call
// when a device is deleted so a later rejoin can alert again).
func (s *Service) ForgetDevice(mac string) {
	if m := normalizeMAC(mac); m != "" {
		s.policy.Forget(m)
	}
}

// ForgetDeviceKey clears the in-process new-device alert memory for a device
// identity: a LAN MAC or a tailnet node id. It is called when a device is
// deleted so a later rejoin can alert again.
func (s *Service) ForgetDeviceKey(network, key string) {
	if network == scanner.NetworkTailnet {
		s.ForgetTailnetNode(key)
		return
	}
	s.ForgetDevice(key)
}

// --- lifecycle ---

// Start runs the capability self-check, binds multicast sockets, launches the
// passive listeners and the probe loop, and kicks off the startup scan (which
// acts as the new-device alert baseline). It blocks until the initial setup is
// done, then returns; all background work stops when ctx is canceled or Stop
// is called.
func (s *Service) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	caps := s.checkCapabilities()
	if caps.Degraded {
		s.log.Warn("degraded mode: active ARP/ICMP probing unavailable",
			"reasons", caps.Reasons)
	} else {
		s.log.Info("capabilities ok", "arp", caps.ARP.Available, "icmp", caps.ICMP.Available,
			"neighbor", caps.Neighbor.Available, "mdns", caps.MDNS.Available, "ssdp", caps.SSDP.Available)
	}

	// Passive listeners.
	if caps.MDNS.Available {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.mdns.Listen(runCtx, func(sit scanner.MDNSSighting) {
				s.onMulticastSighting(runCtx, scanner.Observation{
					IP: sit.IP, Hostname: sit.Hostname, HostnameHint: sit.HostnameHint,
					Vendor: sit.Vendor, Model: sit.Model, Services: sit.Services,
					MDNSServices: sit.MDNSServices, Source: sit.Source,
				})
			})
		}()
	}
	if caps.SSDP.Available {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.ssdp.Listen(runCtx, func(sit scanner.SSDPSighting) {
				s.onMulticastSighting(runCtx, scanner.Observation{
					IP: sit.IP, Hostname: sit.Hostname, Vendor: sit.Vendor, Model: sit.Model,
					Services: sit.Services, Source: sit.Source,
				})
			})
		}()
	}

	// Self row ("本机"): reconcile the LAN self row right away so it exists
	// regardless of Tailscale availability, then periodically. It is created
	// silently (never a new_device alert).
	if err := s.SyncSelf(runCtx); err != nil && runCtx.Err() == nil {
		s.log.Warn("initial self device sync failed", "err", err)
	}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.selfLoop(runCtx)
	}()

	// Probe loop.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.probeLoop(runCtx)
	}()

	// Real-time presence detection: netlink neighbor events + passive ARP
	// sniffing. Both degrade silently when unavailable.
	if s.opts.Iface.Name != "" {
		s.startRealtime(runCtx)
	}

	// Adaptive short-interval probing for recently offline devices.
	if s.opts.FastProbeInterval > 0 && s.opts.RecentOfflineWindow > 0 {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.fastProbeLoop(runCtx)
		}()
	} else {
		s.log.Info("fast probe disabled")
	}

	// Tailscale tailnet sync (local LocalAPI only, no packets). Runs right
	// away while the startup baseline is still active so the first sync
	// never alerts, then periodically.
	if s.tailnet != nil {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.tailnetLoop(runCtx)
		}()
		if s.tailnetWatcher != nil {
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				s.tailnetWatchLoop(runCtx)
			}()
		}
	} else {
		reason := s.opts.TailnetDisabledReason
		if reason == "" {
			reason = "tailscale 未配置"
		}
		s.setTailnetFailure(reason, "")
		s.tailnetSyncMu.Lock()
		s.markSelfTailnetOffline(runCtx, reason, time.Now())
		s.tailnetSyncMu.Unlock()
	}

	// Startup scan: enters the alert baseline first so nothing found during
	// it raises a new_device notification.
	if !s.opts.SkipFirstScan {
		s.startupDone = make(chan struct{})
		s.policy.BeginBaseline()
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			defer s.markStartupDone()
			s.runStartupScan(runCtx)
		}()
	} else {
		s.policy.EndBaseline()
		s.markStartupDone()
		// No startup scan: still recompute automatic LAN duplicate merge
		// groups once so a freshly upgraded database gets its groups without
		// waiting for the next manual scan.
		if merr := s.RecomputeMerges(runCtx); merr != nil && runCtx.Err() == nil {
			s.log.Warn("startup recompute device merges failed", "err", merr)
		}
	}

	// Periodic full discovery scan (LANTERN_SCAN_INTERVAL). Waits for the
	// startup scan/baseline to finish, then fires every ScanInterval.
	if s.opts.ScanInterval > 0 {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.periodicScanLoop(runCtx)
		}()
	} else {
		s.log.Info("periodic discovery scan disabled")
	}
	return nil
}

// markStartupDone closes startupDone exactly once.
func (s *Service) markStartupDone() {
	select {
	case <-s.startupDone:
	default:
		close(s.startupDone)
	}
}

// Stop cancels background work and waits for it to finish, then closes the
// multicast sockets.
func (s *Service) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	s.stopRescan()
	// Closing sockets unblocks reads/joins.
	_ = s.mdns.Close()
	_ = s.ssdp.Close()
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		s.log.Warn("monitor: stop timed out waiting for goroutines")
	}
}

func (s *Service) runStartupScan(ctx context.Context) {
	res, err := s.runScan(ctx, ScanTriggerStartup)
	// Hold the baseline briefly after the scan so late replies to the first
	// discovery round (slow Wi-Fi devices answering ARP/mDNS/SSDP slightly
	// after the scan window) are also treated as known. An explicit manual
	// scan ends the baseline immediately.
	select {
	case <-ctx.Done():
	case <-time.After(s.opts.BaselineHold):
	}
	s.policy.EndBaseline()
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("startup scan failed", "err", err)
		}
		return
	}
	// Also run a short passive-neighbor ingest after the scan baseline ends;
	// devices already present in the DB never alert, so a restart cannot
	// raise a notification storm.
	s.log.Info("startup scan complete", "found", res.Found, "new", res.New, "known", res.Known,
		"duration_ms", res.Duration.Milliseconds())
}

// --- scan scheduling ---

type scanResult struct {
	ScanID   int64
	Found    int
	Known    int
	New      int
	Duration time.Duration
}

// TriggerScan requests an asynchronous manual scan. It returns the scan id
// that will be used (or the id of the scan currently running) and whether the
// request was accepted. A request that arrives while another scan is running
// is queued and runs right after it.
func (s *Service) TriggerScan() (scanID int64, accepted bool) {
	s.scanMu.Lock()
	if s.scan.Running {
		id := s.scan.ScanID
		s.scanMu.Unlock()
		select {
		case s.scanCh <- struct{}{}:
		default:
		}
		return id, true
	}
	id := s.scanSeq + 1
	s.scanMu.Unlock()
	select {
	case s.scanCh <- struct{}{}:
	default:
	}
	return id, true
}

// ScanStatus returns the scan state for /api/scan/status.
func (s *Service) ScanStatus() ScanStatus {
	s.scanMu.Lock()
	st := s.scan
	s.scanMu.Unlock()
	s.nextProbeMu.Lock()
	next := s.nextProbeAt
	s.nextProbeMu.Unlock()
	s.nextScanMu.Lock()
	nextScan := s.nextScanAt
	s.nextScanMu.Unlock()
	out := ScanStatus{
		Running: st.Running, ScanID: st.ScanID, Phase: st.Phase, Trigger: st.Trigger,
		StartedAt: st.StartedAt, FinishedAt: st.FinishedAt, LastScanAt: st.LastScanAt,
		LastDurationMS: st.LastDurationMS, LastFound: st.LastFound, LastNew: st.LastNew,
		LastError: st.LastError, ProbeIntervalSec: int64(s.opts.ProbeInterval.Seconds()),
		ScanIntervalSec: int64(s.opts.ScanInterval / time.Second),
	}
	out.FastProbeIntervalSec, out.RecentOfflineWindowSec, out.FastProbeEnabled = s.fastProbeStatus()
	if !next.IsZero() {
		n := next
		out.NextProbeAt = &n
	}
	if !nextScan.IsZero() {
		n := nextScan
		out.NextScanAt = &n
	}
	return out
}

func (s *Service) setScanPhase(phase string) {
	s.scanMu.Lock()
	s.scan.Phase = phase
	s.scanMu.Unlock()
	if phase != "" {
		s.broadcast(notify.EventScan, map[string]any{
			"phase": phase, "running": phase != "done",
		})
	}
}

// runScan performs one discovery pass: neighbor table snapshot, active ARP
// /24 sweep (when raw sockets work and not in degraded mode), then an active
// mDNS/SSDP query window. It ingests every sighting.
func (s *Service) runScan(ctx context.Context, trigger string) (scanResult, error) {
	if trigger != ScanTriggerStartup {
		// Manual and scheduled scans are never baseline: new MACs alert.
		s.policy.EndBaseline()
	}
	s.scanMu.Lock()
	if s.scan.Running {
		s.scanMu.Unlock()
		return scanResult{}, ErrScanRunning
	}
	s.scanSeq++
	id := s.scanSeq
	start := time.Now()
	s.scan = ScanState{
		Running: true, ScanID: id, Trigger: trigger, StartedAt: &start, Phase: "neighbor",
		LastScanAt: s.scan.LastScanAt, LastDurationMS: s.scan.LastDurationMS,
		LastFound: s.scan.LastFound, LastNew: s.scan.LastNew, LastError: "",
	}
	s.scanMu.Unlock()
	s.broadcast(notify.EventScan, map[string]any{"scan_id": id, "running": true, "trigger": trigger, "phase": "neighbor"})

	seenMAC := map[string]bool{}
	seenIP := map[string]bool{}
	res := scanResult{ScanID: id}
	recordings := 0

	defer func() {
		end := time.Now()
		s.scanMu.Lock()
		s.scan.Running = false
		s.scan.Phase = "done"
		s.scan.FinishedAt = &end
		s.scan.LastScanAt = &end
		s.scan.LastDurationMS = end.Sub(start).Milliseconds()
		if s.scan.LastError == "" {
			s.scan.LastError = ""
		}
		found, newCount := res.Found, res.New
		s.scan.LastFound = found
		s.scan.LastNew = newCount
		s.scanMu.Unlock()
		res.Duration = end.Sub(start)
		s.broadcast(notify.EventScan, map[string]any{
			"scan_id": id, "running": false, "trigger": trigger, "phase": "done",
			"found": res.Found, "new": res.New, "duration_ms": res.Duration.Milliseconds(),
		})
	}()

	// Phase 1: passive neighbor table.
	s.setScanPhase("neighbor")
	entries, nerr := s.neighbor.Read(s.opts.Iface.Name)
	if nerr != nil {
		s.log.Warn("neighbor table read failed", "err", nerr)
	}
	s.observeSecurityNeighbors(entries)
	// Use the gateway hint from the interface info even when the neighbor
	// table is empty.
	if s.opts.Iface.Gateway != "" {
		seenIP[s.opts.Iface.Gateway] = true
	}
	for _, e := range entries {
		if !e.Valid() {
			continue
		}
		if e.State == "INCOMPLETE" || e.State == "FAILED" {
			continue
		}
		obs := scanner.Observation{
			MAC: e.MAC, IP: e.IP, Confirmed: e.Reachable(), Source: "neighbor",
			IsGateway: e.IsRouter || e.IP == s.opts.Iface.Gateway,
		}
		if seenMAC[obs.MAC] && !obs.Confirmed {
			continue
		}
		if rerr := s.ingestObservation(ctx, obs, &res, seenMAC); rerr != nil {
			s.log.Warn("ingest neighbor observation", "err", rerr)
		} else {
			recordings++
		}
		seenIP[e.IP] = true
	}

	// Phase 2: active ARP sweep (skip in degraded mode / no raw sockets).
	if !s.Degraded() && s.Capabilities().ARP.Available {
		s.setScanPhase("arp")
		arpCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		obsList, aerr := s.arp.Scan(arpCtx)
		cancel()
		if aerr != nil {
			s.log.Warn("ARP scan failed", "err", aerr)
			if errors.Is(aerr, scanner.ErrCapabilityUnavailable) {
				s.markArpUnavailable(aerr)
			}
		} else {
			for _, obs := range obsList {
				s.observeSecurityIPMAC(obs.IP, obs.MAC, "arp")
				if rerr := s.ingestObservation(ctx, obs, &res, seenMAC); rerr != nil {
					s.log.Warn("ingest arp observation", "err", rerr)
				} else {
					recordings++
				}
				if obs.IP != "" {
					seenIP[obs.IP] = true
				}
			}
		}
	}

	// Phase 3: active mDNS query window (including reverse PTR queries for
	// the IPs discovered so far).
	reverseIPs := ipList(seenIP)
	if s.Capabilities().MDNS.Available {
		s.setScanPhase("mdns")
		qctx, cancel := context.WithTimeout(ctx, s.opts.ScanWindow+2*time.Second)
		sights, qerr := s.mdns.QueryWithReverse(qctx, s.opts.ScanWindow, reverseIPs)
		cancel()
		if qerr != nil {
			s.log.Debug("mDNS query failed", "err", qerr)
		}
		if sights == nil && qerr == nil {
			sights = []scanner.MDNSSighting{}
		}
		for _, sit := range sights {
			obs := scanner.Observation{
				IP: sit.IP, Hostname: sit.Hostname, HostnameHint: sit.HostnameHint,
				Vendor: sit.Vendor, Model: sit.Model, Services: sit.Services,
				MDNSServices: sit.MDNSServices, Source: sit.Source,
			}
			if rerr := s.ingestIPServiceSighting(ctx, obs, &res, seenMAC); rerr != nil {
				s.log.Warn("ingest mdns sighting", "err", rerr)
			}
			seenIP[sit.IP] = true
		}
	}
	// Phase 3b: unicast QU mDNS fallback directly to known device IPs. This
	// recovers answers the shared multicast socket may miss (multiple mDNS
	// listeners, devices that only answer direct QU queries).
	if len(reverseIPs) > 0 {
		uctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		usights := s.mdns.UnicastQuery(uctx, reverseIPs, 1500*time.Millisecond)
		cancel()
		for _, sit := range usights {
			obs := scanner.Observation{
				IP: sit.IP, Hostname: sit.Hostname, HostnameHint: sit.HostnameHint,
				Vendor: sit.Vendor, Model: sit.Model, Services: sit.Services,
				MDNSServices: sit.MDNSServices, Source: sit.Source,
			}
			if rerr := s.ingestIPServiceSighting(ctx, obs, &res, seenMAC); rerr != nil {
				s.log.Warn("ingest mdns unicast sighting", "err", rerr)
			}
			seenIP[sit.IP] = true
		}
	}

	// Phase 4: active SSDP M-SEARCH window.
	if s.Capabilities().SSDP.Available {
		s.setScanPhase("ssdp")
		qctx, cancel := context.WithTimeout(ctx, s.opts.ScanWindow+2*time.Second)
		sights, qerr := s.ssdp.Query(qctx, s.opts.ScanWindow)
		cancel()
		if qerr != nil {
			s.log.Debug("SSDP query failed", "err", qerr)
		}
		for _, sit := range sights {
			obs := scanner.Observation{
				IP: sit.IP, Hostname: sit.Hostname, Vendor: sit.Vendor, Model: sit.Model,
				Services: sit.Services, Source: sit.Source,
			}
			if rerr := s.ingestIPServiceSighting(ctx, obs, &res, seenMAC); rerr != nil {
				s.log.Warn("ingest ssdp sighting", "err", rerr)
			}
			seenIP[sit.IP] = true
		}
	}

	// Phase 5: Tailscale tailnet node sync (local LocalAPI only; no ARP/ICMP
	// probing and no scanning of 100.64.0.0/10). Runs as a scan phase so a
	// manual scan refreshes tailnet peers immediately. Phase order overall:
	// neighbor -> arp -> mdns -> ssdp -> tailscale -> classify -> done.
	if s.tailnet != nil {
		s.setScanPhase("tailscale")
		if terr := s.syncTailnet(ctx); terr != nil {
			s.log.Debug("tailscale sync during scan failed", "err", terr)
		}
	}

	// Resolve multicast-only IPs to MACs via the neighbor table (an SSDP
	// response does not update the ARP table by itself; a single ICMP/ARP
	// packet will). Best-effort and bounded.
	s.resolveIPsToMACs(ctx, seenIP, seenMAC, &res)

	// Phase 6: identity enrichment (rename hints, fingerprinting, re-classify).
	// LAN devices only: tailnet devices are skipped inside enrichDevices.
	// Only runs during discovery scans (startup / manual), never per probe round.
	s.setScanPhase("classify")
	s.enrichDevices(ctx)

	// Final association pass after the whole discovery scan (tailnet sync and
	// enrich already recompute; this covers observations that did not flip
	// online/IP/created state, e.g. a device that appeared with a new hostname
	// and was already online).
	s.ingestMu.Lock()
	if lerr := s.recomputeLinksLocked(ctx); lerr != nil {
		s.log.Warn("recompute device links after scan failed", "err", lerr)
	}
	if merr := s.recomputeMergesLocked(ctx); merr != nil {
		s.log.Warn("recompute device merges after scan failed", "err", merr)
	}
	s.ingestMu.Unlock()

	if recordings == 0 {
		s.log.Info("scan finished with no observations", "trigger", trigger, "duration_ms", res.Duration.Milliseconds())
	}
	return res, nil
}

func (s *Service) markArpUnavailable(err error) {
	s.capsMu.Lock()
	s.caps.ARP = Capability{Available: false, Reason: err.Error()}
	s.caps.RawSocket = s.caps.ARP.Available || s.caps.ICMP.Available
	s.caps.Degraded = !s.caps.RawSocket
	s.capsMu.Unlock()
}

// resolveIPsToMACs maps IP-only sightings (mDNS/SSDP) to MACs using the
// neighbor table, probing those IPs with a single ICMP/ARP packet when they
// are not yet in the table.
func (s *Service) resolveIPsToMACs(ctx context.Context, seenIP, seenMAC map[string]bool, res *scanResult) {
	var missing []string
	// First, re-read the neighbor table (multicast/unicast traffic may have
	// populated it).
	entries, err := s.neighbor.Read(s.opts.Iface.Name)
	if err == nil {
		s.observeSecurityNeighbors(entries)
		for _, e := range entries {
			if !e.Valid() || e.State == "INCOMPLETE" || e.State == "FAILED" {
				continue
			}
			if seenIP[e.IP] && !seenMAC[e.MAC] {
				obs := scanner.Observation{MAC: e.MAC, IP: e.IP, Confirmed: e.Reachable(), Source: "neighbor"}
				if rerr := s.ingestObservation(ctx, obs, res, seenMAC); rerr == nil {
					seenMAC[e.MAC] = true
				}
			}
			if seenIP[e.IP] {
				seenMAC[e.MAC] = true
			}
		}
	}
	for ip := range seenIP {
		if ip == "" || ip == s.opts.Iface.IP {
			continue
		}
		if s.ipKnownWithMAC(ctx, ip) {
			continue
		}
		missing = append(missing, ip)
	}
	if len(missing) == 0 {
		return
	}
	// One packet to each missing IP: prefer ARP (populates kernel table), else
	// ICMP. In degraded mode skip.
	if s.Degraded() {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if s.Capabilities().ARP.Available {
		obsList, perr := s.arp.Probe(probeCtx, missing, 1500*time.Millisecond)
		if perr == nil {
			for _, obs := range obsList {
				if rerr := s.ingestObservation(ctx, obs, res, seenMAC); rerr == nil {
					seenMAC[obs.MAC] = true
				}
			}
		}
	} else if s.Capabilities().ICMP.Available {
		var wg sync.WaitGroup
		sem := make(chan struct{}, 16)
		for _, ip := range missing {
			wg.Add(1)
			sem <- struct{}{}
			go func(ip string) {
				defer wg.Done()
				defer func() { <-sem }()
				_, _ = s.icmp.Probe(probeCtx, ip)
			}(ip)
		}
		wg.Wait()
	}
	// Re-read the neighbor table after probing.
	entries, err = s.neighbor.Read(s.opts.Iface.Name)
	if err == nil {
		s.observeSecurityNeighbors(entries)
		for _, e := range entries {
			if !e.Valid() || e.State == "INCOMPLETE" || e.State == "FAILED" {
				continue
			}
			if seenIP[e.IP] && !seenMAC[e.MAC] {
				obs := scanner.Observation{MAC: e.MAC, IP: e.IP, Confirmed: e.Reachable(), Source: "neighbor"}
				if rerr := s.ingestObservation(ctx, obs, res, seenMAC); rerr == nil {
					seenMAC[e.MAC] = true
				}
			}
		}
	}
}

// ipKnownWithMAC reports whether the device at ip already has a MAC assigned
// in the store (so no ARP probe is needed for it).
func (s *Service) ipKnownWithMAC(ctx context.Context, ip string) bool {
	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		return false
	}
	for _, d := range devices {
		if d.IsTailnet() {
			continue
		}
		if d.IP == ip && d.MAC != "" {
			return true
		}
	}
	return false
}

// --- ingest pipeline ---

// ingestObservation applies one MAC-bearing observation: creates the device if
// needed, alerts on new MACs, updates identity/IP history, records online/
// offline transitions, and broadcasts SSE device events.
func (s *Service) ingestObservation(ctx context.Context, obs scanner.Observation, res *scanResult, seenMAC map[string]bool) error {
	return s.ingest(ctx, obs, res, seenMAC)
}

// ingestIPServiceSighting applies an IP-only sighting (mDNS/SSDP): if a device
// with that IP exists, it enriches it; otherwise the sighting is kept in a
// small pending map until the neighbor table reveals the MAC.
func (s *Service) ingestIPServiceSighting(ctx context.Context, obs scanner.Observation, res *scanResult, seenMAC map[string]bool) error {
	ip := obs.IP
	if ip == "" {
		return nil
	}
	if ip == s.opts.Iface.IP {
		return nil
	}
	// Find an existing device by IP.
	devices, err := s.opts.Store.ListDevices(ctx)
	if err != nil {
		return err
	}
	var match *scanner.Device
	for i := range devices {
		if devices[i].IsTailnet() {
			continue
		}
		if devices[i].IP == ip {
			match = &devices[i]
			break
		}
	}
	if match == nil {
		// Remember IP-only info so when the MAC is learned (neighbor/ARP)
		// the services are attached. Stored in-memory only; it is a hint.
		s.rememberPending(obs)
		return nil
	}
	if match.IsSelf {
		// Never enrich the self row via mDNS/SSDP sightings.
		return nil
	}
	obs.MAC = match.MAC
	obs.Confirmed = true
	if match.IsGateway || ip == s.opts.Iface.Gateway {
		obs.IsGateway = true
	}
	return s.ingest(ctx, obs, res, seenMAC)
}

type pendingHint struct {
	hostname     string
	hint         string
	vendor       string
	model        string
	services     []string
	mdnsServices []scanner.MDNSServiceInstance
	at           time.Time
}

func (s *Service) rememberPending(obs scanner.Observation) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pending == nil {
		s.pending = map[string]pendingHint{}
	}
	h := s.pending[obs.IP]
	if obs.Hostname != "" {
		h.hostname = obs.Hostname
	}
	if obs.HostnameHint != "" {
		h.hint = obs.HostnameHint
	}
	if obs.Vendor != "" {
		h.vendor = obs.Vendor
	}
	if obs.Model != "" {
		h.model = obs.Model
	}
	h.services = scanner.MergeServices(h.services, obs.Services)
	h.mdnsServices = scanner.MergeMDNSServices(h.mdnsServices, obs.MDNSServices)
	h.at = time.Now()
	s.pending[obs.IP] = h
}

func (s *Service) takePending(ip string) (pendingHint, bool) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	h, ok := s.pending[ip]
	if ok {
		delete(s.pending, ip)
	}
	return h, ok
}

// ingest is the single write path for observations (both MAC and IP-only with
// a resolved MAC). It is serialized by ingestMu.
func (s *Service) ingest(ctx context.Context, obs scanner.Observation, res *scanResult, seenMAC map[string]bool) error {
	mac := normalizeMAC(obs.MAC)
	if mac == "" || scanner.IsZeroMAC(mac) || scanner.IsBroadcastMAC(mac) || scanner.IsMulticastMAC(mac) {
		return nil
	}
	obs.MAC = mac
	if obs.IP == "" {
		return nil
	}
	if ip, ok := scanner.ParseIdentityIP(obs.IP); !ok {
		return nil
	} else {
		obs.IP = ip.String()
	}
	if obs.IP == s.opts.Iface.IP && mac == normalizeMAC(s.opts.Iface.MAC) {
		return nil // ourselves
	}
	obs.Source = defaultSource(obs.Source)
	isGateway := obs.IsGateway || obs.IP == s.opts.Iface.Gateway
	s.observeSecurityIPMAC(obs.IP, mac, obs.Source)

	s.ingestMu.Lock()
	defer s.ingestMu.Unlock()

	now := time.Now().Unix()
	var existing scanner.Device
	exists := false
	if d, err := s.opts.Store.GetDeviceByMAC(ctx, mac); err == nil {
		if d.IsSelf {
			// The LAN self row is owned by the self sync; observations of our
			// own MAC must never create a duplicate or replay transitions.
			return nil
		}
		existing = d
		exists = true
	} else if !errors.Is(err, store.ErrNotFound) {
		return err
	}

	// Merge any pending IP-only hints (mDNS/SSDP info learned before the MAC).
	hint, hasHint := s.takePending(obs.IP)
	if hasHint {
		if obs.Hostname == "" {
			obs.Hostname = hint.hostname
		}
		if obs.HostnameHint == "" {
			obs.HostnameHint = hint.hint
		}
		if obs.Vendor == "" {
			obs.Vendor = hint.vendor
		}
		if obs.Model == "" {
			obs.Model = hint.model
		}
		obs.Services = scanner.MergeServices(obs.Services, hint.services)
		obs.MDNSServices = scanner.MergeMDNSServices(obs.MDNSServices, hint.mdnsServices)
	}

	vendor := obs.Vendor
	if vendor == "" {
		vendor = scanner.LookupVendor(mac)
	}
	if vendor == "" && exists {
		vendor = existing.Vendor
	}

	var cls scanner.Classification
	devType := obs.Type
	if devType == "" || devType == scanner.TypeUnknown {
		hostname := obs.Hostname
		if hostname == "" && exists {
			hostname = existing.Hostname
		}
		hintName := obs.HostnameHint
		services := obs.Services
		model := obs.Model
		var openPorts []int
		if exists {
			services = scanner.MergeServices(existing.Services, services)
			if model == "" {
				model = existing.Model
			}
			openPorts = existing.OpenPorts
		}
		cls = scanner.Classify(scanner.ClassifyInput{
			MAC: mac, Gateway: isGateway, Hostname: hostname, HostnameHint: hintName,
			Vendor: vendor, Model: model, Services: services, OpenPorts: openPorts,
		})
		devType = cls.Type
	} else if obs.Type == scanner.TypeUnknown {
		// Source explicitly said unknown: keep the explanation (e.g. random MAC).
		cls = scanner.Classify(scanner.ClassifyInput{MAC: mac, Gateway: isGateway})
	}

	// Create or enrich the device.
	var dev scanner.Device
	var created bool
	var err error
	if !exists {
		dev, created, err = s.opts.Store.InsertDeviceIfMissing(ctx, scanner.Device{
			MAC: mac, IP: obs.IP, Hostname: obs.Hostname, Vendor: vendor, Type: devType,
			Online: false, IsGateway: isGateway, Services: obs.Services,
			Model: obs.Model, TypeReason: cls.Reason, TypeConfidence: cls.Confidence,
			MDNSServices: obs.MDNSServices,
			FirstSeen:    now, LastSeen: now,
		})
		if err != nil {
			return err
		}
		if created {
			res.New++
			s.log.Info("new device discovered", "mac", mac, "ip", obs.IP, "vendor", vendor, "source", obs.Source)
			// Alert only when not in baseline and not pre-seeded by the
			// explicit DB-insert path.
			if s.policy.ShouldAlert(mac, false) {
				s.emitNewDeviceAlert(ctx, dev)
			}
			// Record creation event.
			_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "seen",
				"首次发现 · "+obs.IP+" · 来源 "+obs.Source, "", now)
		}
	} else {
		dev = existing
		// Track presence of a MAC that was seeded/created earlier but whose
		// events are empty (for example demo seed or API-created).
	}

	// IP history + ip_change event. RecordIP compares against the stored IP,
	// so it must run before UpdateDeviceIdentity overwrites the device's IP.
	ipChanged, oldIP, err := s.opts.Store.RecordIP(ctx, dev.ID, obs.IP, now)
	if err != nil {
		return err
	}
	if ipChanged {
		meta, _ := json.Marshal(map[string]any{"ip": obs.IP, "old_ip": oldIP})
		_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "ip_change",
			"IP 变更 "+oldIP+" → "+obs.IP, string(meta), now)
		s.log.Info("device ip changed", "mac", mac, "old_ip", oldIP, "new_ip", obs.IP)
	}

	// Identity update (IP/hostname/vendor/type/services/gateway).
	isGW := isGateway
	identityChanged := !created && (obs.Hostname != "" && !equalFoldHost(obs.Hostname, dev.Hostname)) ||
		(!created && obs.Model != "" && obs.Model != dev.Model) ||
		(!created && hasNewService(dev.Services, obs.Services))
	if err := s.opts.Store.UpdateDeviceIdentity(ctx, dev.ID, store.DeviceIdentity{
		IP: obs.IP, Hostname: obs.Hostname, Vendor: vendor, Type: devType,
		Services: obs.Services, IsGateway: &isGW, Model: obs.Model,
		TypeReason: cls.Reason, TypeConfidence: cls.Confidence, SeenAt: now,
		MDNSServices: obs.MDNSServices,
	}); err != nil {
		return err
	}

	// Online state transitions via the debounce tracker.
	onlineFlipped := false
	if obs.Confirmed {
		s.tracker.Sync(dev.ID, dev.Online, timeFromUnix(dev.LastSeen))
		flipped := s.tracker.Confirm(dev.ID, time.Now())
		if flipped || !dev.Online {
			changedState, updated, serr := s.opts.Store.SetOnline(ctx, dev.ID, true, now)
			if serr != nil {
				return serr
			}
			if changedState {
				onlineFlipped = true
				_, _ = s.opts.Store.AddDeviceEventAt(ctx, dev.ID, "online",
					"上线 · "+obs.IP+" · 来源 "+obs.Source, "", now)
				s.broadcastDeviceEvent(updated, "")
				s.log.Info("device online", "mac", mac, "ip", obs.IP)
			}
		}
	} else {
		s.tracker.Sync(dev.ID, dev.Online, timeFromUnix(dev.LastSeen))
		s.tracker.Maybe(dev.ID, time.Now())
	}

	res.Found++
	if seenMAC != nil {
		if !seenMAC[mac] {
			res.Known++
		}
		seenMAC[mac] = true
	}

	// Broadcast the device update so the UI refreshes (throttled: only on
	// created, IP change, online flip, or newly learned hostname/services).
	if created || ipChanged || onlineFlipped || !exists {
		updated, gerr := s.opts.Store.GetDevice(ctx, dev.ID)
		if gerr == nil {
			reason := ""
			if !created && !onlineFlipped && ipChanged {
				reason = "ip_change"
			}
			s.broadcastDeviceEvent(updated, reason)
		}
	}
	// A new LAN device, an IP change or an online transition can create,
	// move or clear a LAN <-> Tailnet association (we already hold ingestMu).
	if created || ipChanged || onlineFlipped {
		if lerr := s.recomputeLinksLocked(ctx); lerr != nil {
			s.log.Warn("recompute device links after ingest failed", "err", lerr)
		}
	}
	// Duplicate-device merge evidence lives in hostname/model/services, so a
	// learned identity change (not just create/IP/online) can create or change
	// a merge group.
	if created || ipChanged || onlineFlipped || identityChanged {
		if merr := s.recomputeMergesLocked(ctx); merr != nil {
			s.log.Warn("recompute device merges after ingest failed", "err", merr)
		}
	}
	return nil
}

func (s *Service) emitNewDeviceAlert(ctx context.Context, dev scanner.Device) {
	title := "发现新设备"
	body := dev.IP + " · " + dev.MAC
	if dev.Vendor != "" {
		body += " · " + dev.Vendor
	}
	_, err := s.opts.Center.Notify(ctx, "new_device", title, body, &dev.ID)
	if err != nil {
		s.log.Warn("new device notification failed", "err", err)
		return
	}
	s.log.Info("new device alert sent", "mac", dev.MAC, "ip", dev.IP)
}

func (s *Service) observeSecurityNeighbors(entries []scanner.NeighborEntry) {
	if s.opts.Security != nil && len(entries) > 0 {
		s.opts.Security.ObserveNeighbors(entries)
	}
}

func (s *Service) observeSecurityIPMAC(ip, mac, source string) {
	if s.opts.Security != nil && ip != "" && mac != "" {
		s.opts.Security.ObserveIPMAC(ip, mac, source)
	}
}

func (s *Service) broadcastDeviceEvent(dev scanner.Device, reason string) {
	payload := map[string]any{"id": dev.ID, "online": dev.Online, "device": dev}
	if reason != "" {
		payload["reason"] = reason
	}
	s.broadcast(notify.EventDevice, payload)
}

func (s *Service) broadcast(eventType string, payload any) {
	if s.opts.Center == nil {
		return
	}
	s.opts.Center.Broadcast(notify.Event{Type: eventType, Payload: payload, At: time.Now().Unix()})
}

// onMulticastSighting handles a passive mDNS/SSDP sighting: it confirms the
// device is alive (creating it if a MAC can be resolved from the neighbor
// table) and enriches hostname/vendor/services.
func (s *Service) onMulticastSighting(ctx context.Context, sight scanner.Observation) {
	ip, hostname, vendor, model := sight.IP, sight.Hostname, sight.Vendor, sight.Model
	hintName, services, source := sight.HostnameHint, sight.Services, sight.Source
	if ip == "" || ip == s.opts.Iface.IP {
		return
	}
	sight.IP = ip
	// It is a live sighting: feed the probe-loop online evidence through the
	// normal ingest path if a device exists for this IP, else remember a hint
	// and try a single ARP/ICMP probe to learn its MAC (cheap, one packet,
	// only for IPs we don't know yet).
	st := &scanResult{}
	if err := s.ingestIPServiceSighting(ctx, sight, st, nil); err == nil && st.Found > 0 {
		return
	}
	// Known IP without device is a candidate for MAC resolution via the
	// neighbor table (usually already there after the device sends multicast).
	entries, err := s.neighbor.Read(s.opts.Iface.Name)
	if err == nil {
		for _, e := range entries {
			if e.IP == ip && e.Valid() && e.State != "INCOMPLETE" && e.State != "FAILED" {
				obs := scanner.Observation{
					MAC: e.MAC, IP: ip, Hostname: hostname, HostnameHint: hintName, Vendor: vendor,
					Model: model, Services: services, MDNSServices: sight.MDNSServices,
					Source: source, Confirmed: true,
					IsGateway: ip == s.opts.Iface.Gateway,
				}
				if ierr := s.ingest(ctx, obs, st, nil); ierr == nil {
					return
				}
			}
		}
	}
	s.rememberPending(sight)
}

func normalizeMAC(raw string) string {
	m, err := scanner.NormalizeMAC(raw)
	if err != nil {
		return ""
	}
	return m
}

func defaultSource(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// hasNewService reports whether added contains a service label not present in
// existing (case-insensitive).
func hasNewService(existing, added []string) bool {
	if len(added) == 0 {
		return false
	}
	have := map[string]bool{}
	for _, e := range existing {
		have[strings.ToLower(strings.TrimSpace(e))] = true
	}
	for _, a := range added {
		a = strings.ToLower(strings.TrimSpace(a))
		if a != "" && !have[a] {
			return true
		}
	}
	return false
}

func timeFromUnix(sec int64) time.Time {
	if sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}
