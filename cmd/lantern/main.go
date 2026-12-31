// Command lantern is the LANtern backend: a single static binary that serves
// the HTTP API, the SSE event stream and the embedded web frontend, and runs
// the LAN discovery / liveness monitor.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dovics/lantern/internal/api"
	"github.com/dovics/lantern/internal/auth"
	"github.com/dovics/lantern/internal/config"
	"github.com/dovics/lantern/internal/metrics"
	"github.com/dovics/lantern/internal/monitor"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/security"
	"github.com/dovics/lantern/internal/sshclient"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
	"github.com/dovics/lantern/internal/upnp"
	"github.com/dovics/lantern/internal/web"
	"github.com/dovics/lantern/internal/webhook"
)

func main() {
	if err := run(); err != nil {
		slog.Error("lantern exited with error", "err", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := config.Load()
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	slog.SetDefault(logger)

	logger.Info("starting lantern", "addr", cfg.Addr, "db", cfg.DBPath, "scan_interval", cfg.ScanInterval.String())
	for _, w := range cfg.Warnings {
		logger.Warn("config warning", "msg", w)
	}

	st, err := store.Open(cfg.DBPath)
	if err != nil {
		return err
	}
	defer st.Close()

	// Demo seed: only when explicitly requested (local dev / screenshots).
	if os.Getenv("LANTERN_SEED_DEMO") == "1" {
		if err := st.SeedDemoDevices(context.Background()); err != nil {
			logger.Warn("seed demo devices failed", "err", err)
		} else {
			logger.Info("demo devices seeded (if table was empty)")
		}
	}

	center := notify.NewCenter(st)

	// SSH client / site login: LANTERN_AUTH_RESET=1 wipes the admin account,
	// sessions and every saved SSH credential once (keeps connection configs).
	if cfg.AuthReset {
		if n, rerr := st.ResetAuth(context.Background()); rerr != nil {
			logger.Warn("auth reset failed", "err", rerr)
		} else {
			logger.Info("auth reset applied: admin account, sessions and saved SSH credentials cleared", "secrets_cleared", n)
		}
	}
	// Mark transfers left running by a previous process as failed.
	if n, ferr := st.FailRunningTransfers(context.Background()); ferr != nil {
		logger.Warn("fail running transfers", "err", ferr)
	} else if n > 0 {
		logger.Info("marked interrupted ssh transfers as failed", "count", n)
	}
	vault := auth.NewVault()
	sessions := auth.NewSessionManager(st, cfg.SessionTTL)
	transferMgr := sshclient.NewTransferManager(sshclient.ManagerOptions{
		Store: st, Center: center, Vault: vault, Logger: logger,
	})

	// Resolve the LAN interface. Failure to detect one is not fatal: LANtern
	// still serves the API and the neighbor/multicast-less degraded mode.
	iface, ifaceErr := scanner.DetectInterface(cfg.Iface, cfg.Subnet)
	if ifaceErr != nil {
		logger.Warn("LAN interface detection failed; running without LAN observation", "err", ifaceErr)
		iface = scanner.InterfaceInfo{Name: cfg.Iface}
	} else {
		logger.Info("LAN interface detected",
			"iface", iface.Name, "ip", iface.IP, "subnet", iface.Subnet,
			"gateway", iface.Gateway, "mac", iface.MAC)
	}

	disableActive := os.Getenv("LANTERN_DEGRADED") == "1"

	// Tailscale tailnet discovery: optional enhancement through the local
	// tailscaled LocalAPI Unix socket (no network, no binary in the image).
	// "auto" uses the socket when it exists; missing/unreadable socket just
	// marks capabilities.tailscale unavailable with a reason.
	var tsOpts struct {
		client   monitor.TailnetStatuser
		watcher  monitor.TailnetWatcher
		disabled bool
		reason   string
	}
	if cfg.TailscaleMode == "off" {
		tsOpts.disabled = true
		tsOpts.reason = "Tailscale 已通过 LANTERN_TAILSCALE=off 禁用"
		logger.Info("Tailscale integration disabled by configuration")
	} else {
		tsClient := tailnet.NewClient(cfg.TailscaleSocket)
		if _, statErr := os.Stat(cfg.TailscaleSocket); statErr != nil {
			// Keep the client anyway: syncTailnet records the precise reason
			// (missing socket / permission / not running) in capabilities.
			logger.Info("Tailscale socket not available; tailnet discovery skipped",
				"socket", cfg.TailscaleSocket, "err", statErr)
		} else {
			logger.Info("Tailscale integration enabled",
				"socket", cfg.TailscaleSocket, "refresh", cfg.TailscaleRefresh)
		}
		tsOpts.client = tsClient
		if cfg.TailscaleWatch {
			tsOpts.watcher = tsClient
		}
	}

	// Phase 3 passive security: ARP/IP conflict + gateway-MAC observation and
	// the public exposure self-check. Wired into the monitor as a passive
	// observer and to the UPnP service (set below) for mapping enumeration.
	secOpts := security.Options{
		Store:            st,
		Center:           center,
		Logger:           logger,
		GatewayIP:        iface.Gateway,
		SelfIP:           iface.IP,
		SelfMAC:          iface.MAC,
		ExposureProbeURL: cfg.ExposureProbeURL,
		ReadNeighbors: func() ([]scanner.NeighborEntry, error) {
			return scanner.NewNeighborTable().Read(iface.Name)
		},
	}
	securitySvc := security.New(secOpts)

	mon, err := monitor.New(monitor.Options{
		Store:                 st,
		Center:                center,
		Logger:                logger,
		Iface:                 iface,
		ProbeInterval:         cfg.ProbeInterval,
		ProbeTimeout:          cfg.ProbeTimeout,
		TCPProbePorts:         cfg.TCPProbePorts,
		ScanWindow:            cfg.ScanWindow,
		ScanInterval:          cfg.ScanInterval,
		FastProbeInterval:     cfg.FastProbeInterval,
		RecentOfflineWindow:   cfg.RecentOfflineWindow,
		DisableActive:         disableActive,
		Tailnet:               tsOpts.client,
		TailnetWatch:          tsOpts.watcher,
		TailnetRefresh:        cfg.TailscaleRefresh,
		TailnetDisabled:       tsOpts.disabled,
		TailnetDisabledReason: tsOpts.reason,
		Security:              securitySvc,
		FingerprintPorts:      cfg.FingerprintPorts,
	})
	if err != nil {
		return err
	}

	// UPnP IGD service: port-mapping ledger/keep-alive/rebuild + public IP.
	// Never fatal: router failures degrade to the local ledger and retry with
	// backoff.
	var upnpSvc *upnp.Service
	if !cfg.UPnPDisabled {
		upnpSvc = upnp.New(upnp.Options{
			Store:             st,
			Center:            center,
			Logger:            logger,
			LocalIP:           iface.IP,
			OnlyLocalTargets:  cfg.UPnPOnlyLocalTargets,
			ReconcileInterval: cfg.UPnPInterval,
			PublicIPInterval:  cfg.PublicIPInterval,
			Capabilities:      mon,
		})
		mon.SetStatusProvider(upnpSvc)
		securitySvc.SetUPnPProvider(upnpAdapter{svc: upnpSvc})
	} else {
		mon.SetCapabilities(monitor.Capability{Available: false, Reason: "UPnP 已通过 LANTERN_UPNP_DISABLED=1 禁用"})
		logger.Info("UPnP disabled by configuration")
	}

	// Phase 2 observability: network health, DNS tests, periodic speed tests
	// and IPv6 exposure snapshots. Never fatal: every subsystem degrades
	// independently (errors are logged and recorded, the main service stays up).
	metricsSvc := metrics.New(metrics.Options{
		Store:              st,
		Center:             center,
		Logger:             logger,
		HealthInterval:     cfg.HealthInterval,
		HealthMaxTargets:   cfg.HealthMaxTargets,
		HealthRetention:    cfg.MetricsRetention,
		GatewayIP:          iface.Gateway,
		DNSInterval:        cfg.DNSInterval,
		DNSDomains:         cfg.DNSDomains,
		DNSResolver:        cfg.DNSResolver,
		DNSRetention:       cfg.DNSRetention,
		SpeedInterval:      cfg.SpeedInterval,
		SpeedURL:           cfg.SpeedURL,
		SpeedBytes:         cfg.SpeedBytes,
		SpeedTimeout:       cfg.SpeedTimeout,
		SpeedUploadURL:     cfg.SpeedUploadURL,
		SpeedUploadBytes:   cfg.SpeedUploadBytes,
		SpeedUploadTimeout: cfg.SpeedUploadTimeout,
		IPv6Interval:       cfg.IPv6Interval,
		IPv6Retention:      cfg.IPv6Retention,
	})

	// Phase 3 outbound webhooks: subscribes to the SSE bus, maps events and
	// delivers signed JSON POSTs asynchronously with retry/backoff.
	webhookSvc := webhook.New(webhook.Options{
		Store:       st,
		Center:      center,
		Logger:      logger,
		Timeout:     cfg.WebhookHTTPTimeout,
		QueueSize:   cfg.WebhookQueueSize,
		RetryDelays: cfg.WebhookRetryDelays,
		Version:     version,
	})

	// Embedded frontend. It may be only a placeholder when built without
	// running the web build first; the SPA handler reports that clearly.
	staticFS, err := web.DistFS()
	if err != nil {
		logger.Warn("embedded frontend unavailable", "err", err)
	}

	srv, err := api.New(api.Options{
		Store:      st,
		Center:     center,
		Monitor:    mon,
		UPnP:       upnpSvc,
		Metrics:    metricsSvc,
		Security:   securitySvc,
		Webhooks:   webhookSvc,
		Logger:     logger,
		StaticFS:   staticFS,
		Addr:       cfg.Addr,
		Version:    version,
		SessionTTL: cfg.SessionTTL,
		Vault:      vault,
		Sessions:   sessions,
		Transfers:  transferMgr,
	})
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Addr:              cfg.Addr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	// Bind the listener first so a port conflict is reported clearly.
	ln, err := listenTCP(cfg.Addr)
	if err != nil {
		return fmt.Errorf("http listen on %s: %w", cfg.Addr, err)
	}

	// Demo event ticker: pushes an in-app notification periodically so the
	// SSE stream / notification bell can be exercised. Disabled by default;
	// enable with LANTERN_DEMO_EVENTS=1.
	stopDemo := startDemoEvents(logger, center, os.Getenv("LANTERN_DEMO_EVENTS") == "1")
	defer stopDemo()

	// Start the LAN monitor (capability self-check, passive listeners, probe
	// loop, startup scan).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := mon.Start(ctx); err != nil {
		logger.Warn("monitor start failed; continuing degraded", "err", err)
	}
	defer mon.Stop()
	if upnpSvc != nil {
		if err := upnpSvc.Start(ctx); err != nil {
			logger.Warn("upnp start failed; continuing without UPnP", "err", err)
		}
		defer upnpSvc.Stop()
	}
	if err := metricsSvc.Start(ctx); err != nil {
		logger.Warn("metrics start failed; continuing without background loops", "err", err)
	}
	defer metricsSvc.Stop()
	if err := securitySvc.Start(ctx); err != nil {
		logger.Warn("security start failed; continuing without passive security checks", "err", err)
	}
	defer securitySvc.Stop()
	if err := webhookSvc.Start(ctx); err != nil {
		logger.Warn("webhook start failed; deliveries disabled", "err", err)
	}
	defer webhookSvc.Stop()

	errCh := make(chan error, 1)
	go func() {
		logger.Info("http server listening", "addr", cfg.Addr)
		if err := httpServer.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- fmt.Errorf("http serve: %w", err)
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		logger.Info("shutdown signal received")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("graceful shutdown: %w", err)
	}
	logger.Info("lantern stopped")
	return nil
}

// version is reported by /api/health, /api/system and the webhook User-Agent.
// The single source of truth is the repository-root VERSION file: the
// Dockerfile and Makefile inject it at build time with
// -ldflags "-X main.version=<VERSION>+<GIT_SHA>" (GIT_SHA is omitted for
// local builds that do not pass it). A plain `go build` without ldflags
// keeps this "dev" fallback.
var version = "dev"

// upnpAdapter adapts *upnp.Service to security.UPnPProvider without making
// the security package import upnp (upnp imports monitor, which would cycle).
type upnpAdapter struct{ svc *upnp.Service }

func (a upnpAdapter) ExposureMappings(ctx context.Context) ([]security.MappingView, bool, string) {
	list, err := a.svc.List(ctx)
	if err != nil {
		return nil, false, err.Error()
	}
	out := make([]security.MappingView, 0, len(list.Mappings))
	for _, m := range list.Mappings {
		out = append(out, security.MappingView{
			Protocol: m.Protocol, ExternalPort: m.ExternalPort,
			InternalPort: m.InternalPort, InternalIP: m.InternalIP,
			Description: m.Description, Owned: m.Owned, Deletable: m.Deletable,
		})
	}
	avail := list.Router.Available
	reason := ""
	if !avail {
		reason = list.Router.LastError
		if reason == "" {
			reason = "路由器 UPnP 不可用"
		}
	}
	return out, avail, reason
}

func (a upnpAdapter) PublicIP(ctx context.Context) string {
	ip, _, ok := a.svc.PublicIP(ctx)
	if !ok {
		return ""
	}
	return ip
}

// listenTCP binds the HTTP listen address (with a clear error message).
func listenTCP(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, err
	}
	return ln, nil
}

// startDemoEvents periodically emits a demo notification. Returns a stop func.
func startDemoEvents(logger *slog.Logger, center *notify.Center, enabled bool) func() {
	if !enabled {
		return func() {}
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if _, err := center.Notify(ctx, "info", "演示事件",
					"这是一条示例通知，用于验证 SSE 推送与通知中心。", nil); err != nil && ctx.Err() == nil {
					logger.Warn("demo notification failed", "err", err)
				}
			}
		}
	}()
	return cancel
}
