// Package api serves LANtern's HTTP API, SSE event stream and the embedded
// single-page frontend.
package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/auth"
	"github.com/dovics/lantern/internal/metrics"
	"github.com/dovics/lantern/internal/monitor"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/security"
	"github.com/dovics/lantern/internal/sshclient"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/upnp"
	"github.com/dovics/lantern/internal/webhook"
)

// Server holds the dependencies of the HTTP layer.
type Server struct {
	store    *store.Store
	center   *notify.Center
	monitor  *monitor.Service
	upnp     *upnp.Service
	metrics  *metrics.Service
	security *security.Service
	webhooks *webhook.Service
	log      *slog.Logger

	// Site login / SSH client state.
	vault        *auth.Vault
	sessions     *auth.SessionManager
	limiter      *auth.RateLimiter
	transfers    *sshclient.TransferManager
	termMu       sync.Mutex
	termTokens   map[string]*connectToken
	termActive   int
	authDisabled bool
	mux          *http.ServeMux
	start        time.Time
	addr         string
	version      string
}

// Options configures a Server.
type Options struct {
	Store  *store.Store
	Center *notify.Center
	// Monitor is the discovery/probe service; nil disables scan/wol/status
	// endpoints (degraded to 503) and is used by some tests.
	Monitor *monitor.Service
	// UPnP is the port-mapping/public-IP service; nil degrades the
	// port-mappings endpoints to the local ledger fallback.
	UPnP *upnp.Service
	// Metrics is the Phase 2 observability service (health, DNS, speed, IPv6);
	// nil degrades the /api/metrics/* endpoints to 503. The service catalog
	// (/api/services) is derived from the store and works without it.
	Metrics *metrics.Service
	// Security is the Phase 3 passive ARP security + exposure self-check
	// service; nil degrades /api/security/* to 503.
	Security *security.Service
	// Webhooks is the Phase 3 outbound webhook service; nil degrades
	// /api/webhooks/* to 503 (the events catalog still works).
	Webhooks *webhook.Service
	Logger   *slog.Logger
	// StaticFS, when non-nil, serves embedded frontend assets (already rooted
	// at the dist directory) with SPA fallback to index.html.
	StaticFS staticFS
	// DemoSeedNotification, when true, pushes a demo notification over SSE
	// periodically so the UI event stream can be exercised without a scanner.
	DemoEvents bool
	// Addr and Version are reported by /api/health and /api/system.
	Addr    string
	Version string
	// AuthDisabled bypasses login/CSRF/vault checks (tests and local dev
	// only; production never sets it).
	AuthDisabled bool
	// SessionTTL overrides the login session lifetime (LANTERN_SESSION_TTL).
	SessionTTL time.Duration
	// Vault, SessionManager and TransferManager may be injected by main so
	// other components share the same instances; nil creates defaults.
	Vault     *auth.Vault
	Sessions  *auth.SessionManager
	Transfers *sshclient.TransferManager
}

// New builds the HTTP handler tree.
func New(opts Options) (*Server, error) {
	if opts.Store == nil {
		return nil, fmt.Errorf("api: store is required")
	}
	if opts.Center == nil {
		opts.Center = notify.NewCenter(opts.Store)
	}
	if opts.Logger == nil {
		opts.Logger = slog.Default()
	}
	vault := opts.Vault
	if vault == nil {
		vault = auth.NewVault()
	}
	sessions := opts.Sessions
	if sessions == nil {
		sessions = auth.NewSessionManager(opts.Store, opts.SessionTTL)
	}
	transfers := opts.Transfers
	if transfers == nil {
		transfers = sshclient.NewTransferManager(sshclient.ManagerOptions{
			Store: opts.Store, Center: opts.Center, Vault: vault, Logger: opts.Logger,
		})
	}
	_, _ = opts.Store.FailRunningTransfers(context.Background())
	s := &Server{
		store:        opts.Store,
		center:       opts.Center,
		monitor:      opts.Monitor,
		upnp:         opts.UPnP,
		metrics:      opts.Metrics,
		security:     opts.Security,
		webhooks:     opts.Webhooks,
		log:          opts.Logger,
		vault:        vault,
		sessions:     sessions,
		limiter:      auth.NewRateLimiter(5, 15*time.Minute),
		transfers:    transfers,
		termTokens:   make(map[string]*connectToken),
		authDisabled: opts.AuthDisabled,
		mux:          http.NewServeMux(),
		start:        time.Now(),
		addr:         opts.Addr,
		version:      opts.Version,
	}
	s.routes(opts.StaticFS)
	return s, nil
}

// Handler returns the root HTTP handler (wrapped with request logging and the
// auth/CSRF/vault middleware).
func (s *Server) Handler() http.Handler {
	return s.logRequests(s.authMiddleware(s.mux))
}

func (s *Server) routes(staticFS staticFS) {
	// --- Auth (public) ---
	s.mux.HandleFunc("GET /api/auth/status", s.handleAuthStatus)
	s.mux.HandleFunc("POST /api/auth/setup", s.handleAuthSetup)
	s.mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("POST /api/auth/password", s.handleAuthPassword)

	// --- API ---
	s.mux.HandleFunc("GET /api/health", s.handleHealth)
	s.mux.HandleFunc("GET /api/system", s.handleSystem)
	s.mux.HandleFunc("GET /api/status", s.handleSystem)

	s.mux.HandleFunc("GET /api/devices", s.handleListDevices)
	s.mux.HandleFunc("GET /api/devices/export", s.handleExportDevices)
	s.mux.HandleFunc("POST /api/devices", s.handleCreateDevice)
	s.mux.HandleFunc("GET /api/devices/{id}", s.handleGetDevice)
	s.mux.HandleFunc("PATCH /api/devices/{id}", s.handleUpdateDevice)
	s.mux.HandleFunc("DELETE /api/devices/{id}", s.handleDeleteDevice)
	s.mux.HandleFunc("POST /api/devices/{id}/wol", s.handleWakeOnLAN)
	s.mux.HandleFunc("GET /api/devices/{id}/events", s.handleDeviceEvents)
	s.mux.HandleFunc("GET /api/devices/{id}/ips", s.handleDeviceIPs)
	s.mux.HandleFunc("POST /api/wol", s.handleWakeOnLANMAC)

	// LAN <-> Tailscale device association (computed links + manual overrides).
	s.mux.HandleFunc("GET /api/device-links", s.handleListDeviceLinks)
	s.mux.HandleFunc("POST /api/device-links", s.handleCreateDeviceLink)

	// LAN duplicate-device merges (random-MAC groups + manual overrides).
	s.mux.HandleFunc("GET /api/device-merges", s.handleListDeviceMerges)
	s.mux.HandleFunc("POST /api/device-merges", s.handleCreateDeviceMerge)

	s.mux.HandleFunc("POST /api/scan", s.handleScan)
	s.mux.HandleFunc("GET /api/scan/status", s.handleScanStatus)

	s.mux.HandleFunc("GET /api/port-mappings", s.handleListPortMappings)
	s.mux.HandleFunc("POST /api/port-mappings", s.handleCreatePortMapping)
	s.mux.HandleFunc("DELETE /api/port-mappings/{id}", s.handleDeletePortMapping)
	s.mux.HandleFunc("POST /api/port-mappings/sync", s.handleSyncPortMappings)
	s.mux.HandleFunc("POST /api/port-mappings/{id}/renew", s.handleRenewPortMapping)
	s.mux.HandleFunc("GET /api/upnp/status", s.handleUPnPStatus)

	s.mux.HandleFunc("GET /api/notifications", s.handleListNotifications)
	s.mux.HandleFunc("POST /api/notifications/{id}/read", s.handleMarkNotificationRead)
	s.mux.HandleFunc("POST /api/notifications/read-all", s.handleMarkAllNotificationsRead)

	s.mux.HandleFunc("GET /api/settings", s.handleListSettings)
	s.mux.HandleFunc("PUT /api/settings/{key}", s.handleSetSetting)

	s.mux.HandleFunc("GET /api/services", s.handleListServices)
	s.mux.HandleFunc("POST /api/services/rescan", s.handleServicesRescan)

	// Phase 2 metrics: health (B), DNS (C1), speed (C2), IPv6 (D).
	s.mux.HandleFunc("GET /api/metrics/health/targets", s.handleHealthTargets)
	s.mux.HandleFunc("PUT /api/metrics/health/targets", s.handleSetHealthTargets)
	s.mux.HandleFunc("POST /api/metrics/health/check", s.handleHealthCheck)
	s.mux.HandleFunc("GET /api/metrics/health/series", s.handleHealthSeries)
	s.mux.HandleFunc("GET /api/metrics/health/summary", s.handleHealthSummary)
	s.mux.HandleFunc("POST /api/metrics/dns/test", s.handleDNSTest)
	s.mux.HandleFunc("GET /api/metrics/dns", s.handleDNS)
	s.mux.HandleFunc("POST /api/metrics/speed/test", s.handleSpeedTest)
	s.mux.HandleFunc("GET /api/metrics/speed", s.handleSpeed)
	s.mux.HandleFunc("GET /api/metrics/ipv6", s.handleIPv6)
	s.mux.HandleFunc("POST /api/metrics/ipv6/check", s.handleIPv6Check)

	// Phase 3: ARP security, public exposure self-check, webhooks.
	s.mux.HandleFunc("GET /api/security/events", s.handleSecurityEvents)
	s.mux.HandleFunc("GET /api/security/status", s.handleSecurityStatus)
	s.mux.HandleFunc("POST /api/security/gateway/accept", s.handleSecurityGatewayAccept)
	s.mux.HandleFunc("POST /api/security/events/{id}/ack", s.handleSecurityEventAck)
	s.mux.HandleFunc("POST /api/security/ack-all", s.handleSecurityAckAll)
	s.mux.HandleFunc("GET /api/security/exposure", s.handleSecurityExposure)
	s.mux.HandleFunc("POST /api/security/exposure/check", s.handleSecurityExposureCheck)
	s.mux.HandleFunc("GET /api/webhooks", s.handleListWebhooks)
	s.mux.HandleFunc("POST /api/webhooks", s.handleCreateWebhook)
	s.mux.HandleFunc("GET /api/webhooks/events", s.handleWebhookEvents)
	s.mux.HandleFunc("PUT /api/webhooks/{id}", s.handleUpdateWebhook)
	s.mux.HandleFunc("DELETE /api/webhooks/{id}", s.handleDeleteWebhook)
	s.mux.HandleFunc("POST /api/webhooks/{id}/test", s.handleTestWebhook)
	s.mux.HandleFunc("GET /api/webhooks/{id}/deliveries", s.handleWebhookDeliveries)

	// Custom topology boards (user-defined canvases + node positions).
	s.mux.HandleFunc("GET /api/topology/boards", s.handleListBoards)
	s.mux.HandleFunc("POST /api/topology/boards", s.handleCreateBoard)
	s.mux.HandleFunc("GET /api/topology/boards/{id}", s.handleGetBoard)
	s.mux.HandleFunc("PUT /api/topology/boards/{id}", s.handleUpdateBoard)
	s.mux.HandleFunc("DELETE /api/topology/boards/{id}", s.handleDeleteBoard)

	// SSH client: connections, terminal, files, device-to-device transfers.
	s.mux.HandleFunc("GET /api/ssh/connections", s.handleListSSHConnections)
	s.mux.HandleFunc("POST /api/ssh/connections", s.handleCreateSSHConnection)
	s.mux.HandleFunc("GET /api/ssh/connections/{id}", s.handleGetSSHConnection)
	s.mux.HandleFunc("PUT /api/ssh/connections/{id}", s.handleUpdateSSHConnection)
	s.mux.HandleFunc("DELETE /api/ssh/connections/{id}", s.handleDeleteSSHConnection)
	s.mux.HandleFunc("POST /api/ssh/connections/{id}/test", s.handleTestSSHConnection)
	s.mux.HandleFunc("POST /api/ssh/connections/{id}/host-key", s.handleAcceptSSHHostKey)
	s.mux.HandleFunc("POST /api/ssh/connections/{id}/terminal/prepare", s.handleTerminalPrepare)
	s.mux.HandleFunc("GET /api/ssh/connections/{id}/terminal", s.handleTerminalWS)
	s.mux.HandleFunc("GET /api/ssh/connections/{id}/fs", s.handleFsList)
	s.mux.HandleFunc("GET /api/ssh/connections/{id}/fs/stat", s.handleFsStat)
	s.mux.HandleFunc("POST /api/ssh/connections/{id}/fs/mkdir", s.handleFsMkdir)
	s.mux.HandleFunc("POST /api/ssh/connections/{id}/fs/rename", s.handleFsRename)
	s.mux.HandleFunc("POST /api/ssh/connections/{id}/fs/delete", s.handleFsDelete)
	s.mux.HandleFunc("POST /api/ssh/connections/{id}/fs/upload", s.handleFsUpload)
	s.mux.HandleFunc("GET /api/ssh/connections/{id}/fs/download", s.handleFsDownload)
	s.mux.HandleFunc("POST /api/ssh/transfers", s.handleCreateTransfer)
	s.mux.HandleFunc("GET /api/ssh/transfers", s.handleListTransfers)
	s.mux.HandleFunc("POST /api/ssh/transfers/{id}/cancel", s.handleCancelTransfer)
	s.mux.HandleFunc("DELETE /api/ssh/transfers/{id}", s.handleDeleteTransfer)

	s.mux.HandleFunc("GET /api/events", s.handleSSE)

	// --- Frontend (SPA) ---
	if staticFS != nil {
		s.mux.Handle("/", spaHandler(staticFS))
	} else {
		s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
	}
}

func (s *Server) logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		// SSE connections are long-lived; log at debug-ish level once closed.
		s.log.Info("http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rec.status,
			"duration_ms", time.Since(start).Milliseconds(),
		)
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wroteHeader {
		r.status = code
		r.wroteHeader = true
	}
	r.ResponseWriter.WriteHeader(code)
}

// Flush lets SSE work through the logging wrapper.
func (r *statusRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap exposes the underlying ResponseWriter to http.ResponseController.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Hijack lets gorilla/websocket upgrade through the logging wrapper (the
// embedded http.ResponseWriter interface does not promote http.Hijacker).
func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	h, ok := r.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, fmt.Errorf("hijack: underlying ResponseWriter is not an http.Hijacker")
	}
	if !r.wroteHeader {
		r.status = http.StatusSwitchingProtocols
		r.wroteHeader = true
	}
	return h.Hijack()
}

// healthResponse is the /api/health payload. Existing fields are kept for
// compatibility; capabilities/port/interface/degraded are additive.
type healthResponse struct {
	Status       string               `json:"status"` // ok | degraded
	Service      string               `json:"service"`
	DB           string               `json:"db"` // ok | error
	UptimeSec    int64                `json:"uptime_sec"`
	Subscribers  int                  `json:"subscribers"`
	Time         int64                `json:"time"`
	Degraded     bool                 `json:"degraded"`
	Capabilities monitor.Capabilities `json:"capabilities"`
	Port         string               `json:"port,omitempty"`
	Interface    *ifaceSummary        `json:"interface,omitempty"`
	Scan         *monitor.ScanStatus  `json:"scan,omitempty"`
	Version      string               `json:"version,omitempty"`
	PublicIP     string               `json:"public_ip,omitempty"`
	UPnP         *upnp.SystemStatus   `json:"upnp,omitempty"`
}

// ifaceSummary is the public interface description (no raw hardware bytes).
type ifaceSummary struct {
	Name      string `json:"name"`
	IP        string `json:"ip"`
	Subnet    string `json:"subnet"`
	Broadcast string `json:"broadcast"`
	Gateway   string `json:"gateway"`
	MAC       string `json:"mac"`
}

func (s *Server) ifaceSummary() *ifaceSummary {
	if s.monitor == nil {
		return nil
	}
	i := s.monitor.Interface()
	return &ifaceSummary{
		Name: i.Name, IP: i.IP, Subnet: i.Subnet, Broadcast: i.Broadcast,
		Gateway: i.Gateway, MAC: i.MAC,
	}
}

// handleHealth reports process liveness, DB ping, capability self-check and
// interface/scan summary.
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	dbOK := true
	if err := s.store.DB().PingContext(ctx); err != nil {
		dbOK = false
	}
	resp := healthResponse{
		Status:      map[bool]string{true: "ok", false: "degraded"}[dbOK],
		Service:     "lantern",
		DB:          map[bool]string{true: "ok", false: "error"}[dbOK],
		UptimeSec:   int64(time.Since(s.start).Seconds()),
		Subscribers: s.center.SubscriberCount(),
		Time:        time.Now().Unix(),
		Port:        s.addr,
		Version:     s.version,
	}
	if s.monitor != nil {
		caps := s.monitor.Capabilities()
		resp.Capabilities = caps
		resp.Degraded = !dbOK || caps.Degraded
		resp.Interface = s.ifaceSummary()
		st := s.monitor.ScanStatus()
		resp.Scan = &st
	} else {
		resp.Capabilities = monitor.Capabilities{
			ARP:       monitor.Capability{Available: false, Reason: "monitor 未启动"},
			ICMP:      monitor.Capability{Available: false, Reason: "monitor 未启动"},
			Neighbor:  monitor.Capability{Available: false, Reason: "monitor 未启动"},
			MDNS:      monitor.Capability{Available: false, Reason: "monitor 未启动"},
			SSDP:      monitor.Capability{Available: false, Reason: "monitor 未启动"},
			Tailscale: monitor.TailscaleCapability{Available: false, Reason: "monitor 未启动"},
		}
		resp.Degraded = true
	}
	// Public IP: from the monitor StatusProvider when available, otherwise
	// directly from the UPnP service (tests / monitor-less setups).
	if s.monitor != nil {
		if st := s.monitor.Status(); st.PublicIP != "" {
			resp.PublicIP = st.PublicIP
		}
	}
	resp.UPnP = s.upnpStatusOrNil()
	if resp.PublicIP == "" && resp.UPnP != nil {
		resp.PublicIP = resp.UPnP.PublicIP
	}
	status := http.StatusOK
	if !dbOK {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, resp)
}

// systemResponse is the /api/system payload: capabilities, interface, scan
// state, notification subscriber count and network status (public IP is
// filled by the UPnP worker's StatusProvider when registered).
type systemResponse struct {
	Service      string                   `json:"service"`
	Version      string                   `json:"version,omitempty"`
	UptimeSec    int64                    `json:"uptime_sec"`
	Time         int64                    `json:"time"`
	Addr         string                   `json:"addr,omitempty"`
	Degraded     bool                     `json:"degraded"`
	Capabilities monitor.Capabilities     `json:"capabilities"`
	Interface    *ifaceSummary            `json:"interface,omitempty"`
	Scan         *monitor.ScanStatus      `json:"scan,omitempty"`
	Network      *monitor.NetworkStatus   `json:"network,omitempty"`
	UPnP         *upnp.SystemStatus       `json:"upnp,omitempty"`
	Tailscale    *monitor.TailscaleStatus `json:"tailscale,omitempty"`
	DeviceCount  int                      `json:"device_count"`
	OnlineCount  int                      `json:"online_count"`
	Subscribers  int                      `json:"subscribers"`
	PublicIP     string                   `json:"public_ip,omitempty"`
	Metrics      *metricsSummary          `json:"metrics,omitempty"`
	Security     *securitySummary         `json:"security,omitempty"`
}

// securitySummary is an optional compact view of the Phase 3 security and
// webhook state in /api/system.
type securitySummary struct {
	Risk              string `json:"risk"`
	Events24h         int    `json:"events_24h"`
	UnackedHigh       int    `json:"unacked_high"`
	GatewayMACMatches bool   `json:"gateway_mac_matches"`
	ExposureRisk      string `json:"exposure_risk"`
	ExposureScore     int    `json:"exposure_score"`
	WebhooksEnabled   int    `json:"webhooks_enabled"`
}

// securitySystemSummary builds the compact security summary for /api/system
// without running any network I/O (reads stored state only).
func (s *Server) securitySystemSummary() *securitySummary {
	if s.security == nil && s.webhooks == nil {
		return nil
	}
	sum := &securitySummary{Risk: "none", GatewayMACMatches: true, ExposureRisk: "none"}
	if s.security != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if st, err := s.security.Status(ctx); err == nil {
			sum.Risk = st.Risk
			sum.Events24h = st.Events24h
			sum.UnackedHigh = st.UnackedHigh
			sum.GatewayMACMatches = st.Gateway.MACMatches
			sum.ExposureRisk = st.Exposure.Risk
			sum.ExposureScore = st.Exposure.Score
		}
		cancel()
	}
	if s.webhooks != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if hooks, err := s.webhooks.List(ctx); err == nil {
			for _, h := range hooks {
				if h.Enabled {
					sum.WebhooksEnabled++
				}
			}
		}
		cancel()
	}
	return sum
}

// metricsSummary is an optional compact view of the Phase 2 metrics state in
// /api/system (not required by the frontend; informational).
type metricsSummary struct {
	HealthTargets  int    `json:"health_targets"`
	HealthInterval int64  `json:"health_interval_sec"`
	DNSInterval    int64  `json:"dns_interval_sec"`
	DNSResolver    string `json:"dns_resolver"`
	SpeedInterval  int64  `json:"speed_interval_sec"`
	SpeedRunning   bool   `json:"speed_running"`
	IPv6Interval   int64  `json:"ipv6_interval_sec"`
	IPv6Available  bool   `json:"ipv6_available"`
	IPv6Risk       string `json:"ipv6_exposed_risk,omitempty"`
}

func (s *Server) handleSystem(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 300*time.Millisecond)
	defer cancel()
	_ = ctx
	devices, err := s.store.ListDevices(r.Context())
	if err != nil {
		s.log.Error("system: list devices", "err", err)
		writeError(w, http.StatusInternalServerError, "failed to list devices")
		return
	}
	resp := systemResponse{
		Service:     "lantern",
		Version:     s.version,
		UptimeSec:   int64(time.Since(s.start).Seconds()),
		Time:        time.Now().Unix(),
		Addr:        s.addr,
		DeviceCount: len(devices),
		Subscribers: s.center.SubscriberCount(),
	}
	for _, d := range devices {
		if d.Online {
			resp.OnlineCount++
		}
	}
	if s.monitor != nil {
		caps := s.monitor.Capabilities()
		resp.Capabilities = caps
		resp.Degraded = caps.Degraded
		resp.Interface = s.ifaceSummary()
		st := s.monitor.ScanStatus()
		resp.Scan = &st
		netStatus := s.monitor.Status()
		resp.Network = &netStatus
		resp.PublicIP = netStatus.PublicIP
	} else {
		resp.Degraded = true
	}
	resp.UPnP = s.upnpStatusOrNil()
	if resp.PublicIP == "" && resp.UPnP != nil {
		resp.PublicIP = resp.UPnP.PublicIP
	}
	if s.monitor != nil {
		ts := s.monitor.TailscaleStatus()
		resp.Tailscale = &ts
	}
	resp.Metrics = s.metricsSummary()
	resp.Security = s.securitySystemSummary()
	writeJSON(w, http.StatusOK, resp)
}

// metricsSummary builds the compact metrics state for /api/system.
func (s *Server) metricsSummary() *metricsSummary {
	if s.metrics == nil {
		return nil
	}
	ms := &metricsSummary{
		SpeedRunning: s.metrics.Speed().Running(),
		DNSResolver:  s.metrics.DNS().ResolverLabel(),
	}
	if t, err := s.metrics.Health().Targets(context.Background()); err == nil {
		ms.HealthTargets = len(t.Targets)
		ms.HealthInterval = t.IntervalSec
	}
	ms.DNSInterval = s.metrics.DNS().IntervalSec()
	ms.SpeedInterval = s.metrics.Speed().IntervalSec()
	ms.IPv6Interval = s.metrics.IPv6().IntervalSec()
	if ts, doc, ok, err := s.store.LatestIPv6Snapshot(context.Background()); err == nil && ok && ts > 0 {
		var v6 struct {
			Available bool `json:"available"`
			Summary   struct {
				ExposedRisk string `json:"exposed_risk"`
			} `json:"summary"`
		}
		if json.Unmarshal([]byte(doc), &v6) == nil {
			ms.IPv6Available = v6.Available
			ms.IPv6Risk = v6.Summary.ExposedRisk
		}
	}
	return ms
}

// handleSSE streams notification-center events to the browser.
func (s *Server) handleSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	events, cancel := s.center.Subscribe()
	defer cancel()

	// Tell the browser to wait 3s before reconnecting after a drop.
	fmt.Fprint(w, "retry: 3000\n\n")
	hello, _ := json.Marshal(map[string]any{"type": notify.EventHeartbeat, "at": time.Now().Unix()})
	fmt.Fprintf(w, "event: hello\ndata: %s\n\n", hello)
	flusher.Flush()

	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			hb, _ := json.Marshal(map[string]any{"type": notify.EventHeartbeat, "at": time.Now().Unix()})
			fmt.Fprintf(w, "event: heartbeat\ndata: %s\n\n", hb)
			flusher.Flush()
		case ev, ok := <-events:
			if !ok {
				return
			}
			data, err := json.Marshal(ev)
			if err != nil {
				s.log.Warn("sse marshal event", "err", err)
				continue
			}
			fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.Type, data)
			flusher.Flush()
		}
	}
}
