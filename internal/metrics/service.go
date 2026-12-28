// Package metrics implements LANtern's Phase 2 observability services:
// the derived service catalog (A), low-frequency network health probes (B),
// DNS resolution tests (C1), periodic speed tests (C2) and IPv6 exposure
// observation (D). Everything is designed to be low-frequency, small-sample
// and gracefully degrading: a failing subsystem never blocks the main service.
package metrics

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/store"
)

// Options configures the combined metrics Service. Zero values pick sensible
// defaults; a negative interval disables that background loop while keeping
// manual triggering available.
type Options struct {
	Store  *store.Store
	Center *notify.Center
	Logger *slog.Logger

	// Now is the clock (tests); defaults to time.Now.
	Now func() time.Time

	// --- B. network health ---
	// HealthInterval is the probe period (default 60s; 0 disables the loop).
	HealthInterval time.Duration
	// HealthMaxTargets caps the number of monitored targets (default 8).
	HealthMaxTargets int
	// HealthRetention is how long samples are kept (default 168h).
	HealthRetention time.Duration
	// GatewayIP is the detected default-gateway IPv4, used when no device is
	// flagged is_gateway yet (initial target seeding / health summary hint).
	GatewayIP string
	// HealthEndpoint is the ICMP/TCP probe backend; nil uses real pro-bing
	// ICMP with TCP connect fallback.
	HealthEndpoint HealthEndpoint
	// HealthTCPFallback reports whether the TCP fallback should be used when
	// ICMP is unavailable (default true).
	DisableTCPFallback bool

	// --- C1. DNS ---
	// DNSInterval is the periodic DNS test period (default 300s; 0 disables).
	DNSInterval time.Duration
	// DNSDomains is the list of domains tested each round.
	DNSDomains []string
	// DNSResolver is the resolver IP ("192.168.1.1"); empty = system resolver.
	DNSResolver string
	// DNSRetention is how long DNS samples are kept (default 720h = 30d).
	DNSRetention time.Duration
	// DNSLookup overrides the resolver lookup (tests). When nil the real
	// net.Resolver is used (custom dialer when DNSResolver is set).
	DNSLookup LookupFunc
	// DNSRoundTimeout bounds one full round (default 8s).
	DNSRoundTimeout time.Duration

	// --- C2. speed ---
	// SpeedInterval is the periodic speed test period (default 1800s; 0
	// disables). The first automatic run is delayed by SpeedInitialDelay.
	SpeedInterval time.Duration
	// SpeedInitialDelay delays the first automatic run after Start (default 30s).
	SpeedInitialDelay time.Duration
	// SpeedURL is the download URL.
	SpeedURL string
	// SpeedBytes is the maximum number of bytes to download (Range request).
	SpeedBytes int64
	// SpeedTimeout is the overall request timeout (default 20s).
	SpeedTimeout time.Duration
	// SpeedRetention is how long speed samples are kept (default 90 days).
	SpeedRetention time.Duration
	// SpeedRunner overrides the downloader (tests).
	SpeedRunner SpeedRunner
	// SpeedUploadURL is the upload endpoint (e.g.
	// https://speed.cloudflare.com/__up). Empty disables upload tests: the
	// API reports upload_url "" and samples carry up_ok=null. config.Load
	// supplies DefaultSpeedUploadURL unless LANTERN_SPEED_UPLOAD_URL is
	// explicitly set to the empty string. (Zero-value Options therefore
	// disable uploads, which keeps unit tests off the network.)
	SpeedUploadURL string
	// SpeedUploadBytes is the number of bytes POSTed per upload test
	// (default DefaultSpeedUploadBytes = 5,000,000).
	SpeedUploadBytes int64
	// SpeedUploadTimeout is the overall upload request timeout (default
	// DefaultSpeedUploadTimeout = 20s).
	SpeedUploadTimeout time.Duration
	// SpeedUploadRunner overrides the uploader (tests).
	SpeedUploadRunner UploadRunner

	// --- D. IPv6 ---
	// IPv6Interval is the snapshot period (default 600s; 0 disables).
	IPv6Interval time.Duration
	// IPv6Retention is how long historical snapshots are kept (default 30d).
	IPv6Retention time.Duration
	// IPv6Collector overrides the snapshot collector (tests).
	IPv6Collector IPv6Collector
	// ProcNetDir overrides /proc/net (tests).
	ProcNetDir string
}

// Service owns the Phase 2 observability loops and exposes the operations
// used by the HTTP API. It is safe for concurrent use.
type Service struct {
	opts   Options
	store  *store.Store
	center *notify.Center
	log    *slog.Logger
	now    func() time.Time

	health *HealthService
	dns    *DNSService
	speed  *SpeedService
	ipv6   *IPv6Service

	cancel  context.CancelFunc
	ctxMu   sync.RWMutex
	baseCtx context.Context
	wg      sync.WaitGroup
}

// runCtx returns the service's lifetime context (context.Background before
// Start) so detached background work stops with Stop().
func (s *Service) runCtx() context.Context {
	s.ctxMu.RLock()
	defer s.ctxMu.RUnlock()
	if s.baseCtx != nil {
		return s.baseCtx
	}
	return context.Background()
}

// New constructs the combined service. It does not start background loops;
// call Start for that.
func New(opts Options) *Service {
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.HealthInterval == 0 {
		opts.HealthInterval = 60 * time.Second
	}
	if opts.HealthMaxTargets <= 0 {
		opts.HealthMaxTargets = 8
	}
	if opts.HealthRetention <= 0 {
		opts.HealthRetention = 168 * time.Hour
	}
	if opts.DNSInterval == 0 {
		opts.DNSInterval = 300 * time.Second
	}
	if len(opts.DNSDomains) == 0 {
		opts.DNSDomains = DefaultDNSDomains()
	}
	if opts.DNSRetention <= 0 {
		opts.DNSRetention = 720 * time.Hour
	}
	if opts.DNSRoundTimeout <= 0 {
		opts.DNSRoundTimeout = 8 * time.Second
	}
	if opts.SpeedInterval == 0 {
		opts.SpeedInterval = 1800 * time.Second
	}
	if opts.SpeedInitialDelay == 0 {
		opts.SpeedInitialDelay = 30 * time.Second
	}
	if opts.SpeedURL == "" {
		opts.SpeedURL = DefaultSpeedURL
	}
	if opts.SpeedBytes <= 0 {
		opts.SpeedBytes = DefaultSpeedBytes
	}
	if opts.SpeedTimeout <= 0 {
		opts.SpeedTimeout = 20 * time.Second
	}
	if opts.SpeedRetention <= 0 {
		opts.SpeedRetention = 90 * 24 * time.Hour
	}
	if opts.SpeedUploadBytes <= 0 {
		opts.SpeedUploadBytes = DefaultSpeedUploadBytes
	}
	if opts.SpeedUploadTimeout <= 0 {
		opts.SpeedUploadTimeout = DefaultSpeedUploadTimeout
	}
	if opts.IPv6Interval == 0 {
		opts.IPv6Interval = 600 * time.Second
	}
	if opts.IPv6Retention <= 0 {
		opts.IPv6Retention = 30 * 24 * time.Hour
	}
	if opts.ProcNetDir == "" {
		opts.ProcNetDir = "/proc/net"
	}
	s := &Service{
		opts:   opts,
		store:  opts.Store,
		center: opts.Center,
		log:    opts.Logger,
		now:    opts.Now,
	}
	s.health = newHealthService(s)
	s.dns = newDNSService(s)
	s.speed = newSpeedService(s)
	s.ipv6 = newIPv6Service(s)
	return s
}

// Health returns the network-health sub-service.
func (s *Service) Health() *HealthService { return s.health }

// DNS returns the DNS test sub-service.
func (s *Service) DNS() *DNSService { return s.dns }

// Speed returns the speed test sub-service.
func (s *Service) Speed() *SpeedService { return s.speed }

// IPv6 returns the IPv6 exposure sub-service.
func (s *Service) IPv6() *IPv6Service { return s.ipv6 }

// Start launches the background loops enabled by the configuration and runs
// the one-time setup (initial health targets, initial IPv6 snapshot). It
// returns immediately; Stop cancels and waits for everything.
func (s *Service) Start(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.ctxMu.Lock()
	s.baseCtx = runCtx
	s.ctxMu.Unlock()

	// Initial health targets: gateway + up to 5 online LAN devices when the
	// table is empty.
	if err := s.health.ensureTargets(runCtx); err != nil {
		s.log.Warn("metrics: init health targets failed", "err", err)
	}
	// Initial IPv6 snapshot so GET /api/metrics/ipv6 has data immediately.
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		if _, err := s.ipv6.Snapshot(runCtx, false); err != nil && runCtx.Err() == nil {
			s.log.Warn("metrics: initial ipv6 snapshot failed", "err", err)
		}
	}()

	startLoop := func(name string, interval time.Duration, fn func(context.Context)) {
		if interval <= 0 {
			s.log.Info("metrics loop disabled", "loop", name)
			return
		}
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			fn(runCtx)
		}()
	}
	startLoop("health", s.opts.HealthInterval, s.health.loop)
	startLoop("dns", s.opts.DNSInterval, s.dns.loop)
	startLoop("speed", s.opts.SpeedInterval, s.speed.loop)
	startLoop("ipv6", s.opts.IPv6Interval, s.ipv6.loop)
	return nil
}

// Stop cancels background work and waits for it to finish.
func (s *Service) Stop() {
	if s.cancel != nil {
		s.cancel()
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		s.log.Warn("metrics: stop timed out waiting for goroutines")
	}
}

// broadcast sends an SSE "metrics" event with payload {"kind": kind, "at": ts}.
func (s *Service) broadcast(kind string, at int64) {
	if s.center == nil {
		return
	}
	if at == 0 {
		at = s.now().Unix()
	}
	s.center.Broadcast(notify.Event{
		Type:    notify.EventMetrics,
		Payload: map[string]any{"kind": kind, "at": at},
		At:      at,
	})
}
