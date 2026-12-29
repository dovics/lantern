// Package config loads LANtern runtime configuration from environment
// variables, falling back to local-development defaults.
package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// Default values shared with the Dockerfile / docker-compose.yml.
const (
	DefaultAddr             = ":18080"
	DefaultProbeInterval    = 45 * time.Second
	DefaultProbeTimeout     = time.Second
	DefaultScanWindow       = 3 * time.Second
	DefaultProbePorts       = "80,443,22,445,62078"
	DefaultUPnPInterval     = 60 * time.Second
	DefaultPublicIPInterval = 60 * time.Second
	MinPublicIPInterval     = 15 * time.Second
	// DefaultScanInterval is the periodic full discovery scan period
	// (LANTERN_SCAN_INTERVAL; default 1h; "0"/"off" disables).
	DefaultScanInterval = time.Hour
	// MinScanInterval / MaxScanInterval clamp LANTERN_SCAN_INTERVAL.
	MinScanInterval = time.Minute
	MaxScanInterval = 24 * time.Hour
	// DefaultFastProbeInterval is the adaptive fast probe tick for recently
	// offline devices (LANTERN_FAST_PROBE_INTERVAL; default 5s; "0"/"off"
	// disables).
	DefaultFastProbeInterval = 5 * time.Second
	// MinFastProbeInterval / MaxFastProbeInterval clamp LANTERN_FAST_PROBE_INTERVAL.
	MinFastProbeInterval = time.Second
	MaxFastProbeInterval = 60 * time.Second
	// DefaultRecentOfflineWindow is how long after going offline a device
	// stays eligible for fast probing (LANTERN_RECENT_OFFLINE_WINDOW; default
	// 5m; "0"/"off" disables fast probing).
	DefaultRecentOfflineWindow = 5 * time.Minute
	// MinRecentOfflineWindow / MaxRecentOfflineWindow clamp
	// LANTERN_RECENT_OFFLINE_WINDOW.
	MinRecentOfflineWindow = 10 * time.Second
	MaxRecentOfflineWindow = time.Hour
	// DefaultTailscaleSocket is tailscaled's LocalAPI Unix socket.
	DefaultTailscaleSocket = "/var/run/tailscale/tailscaled.sock"
	// DefaultTailscaleRefresh is the tailnet status sync period.
	DefaultTailscaleRefresh = 60 * time.Second
	// DefaultTailscaleMode is "auto": use the socket when it exists and is
	// readable, otherwise skip silently and report why in capabilities.
	DefaultTailscaleMode = "auto"

	// Phase 2 metrics defaults.
	DefaultHealthInterval     = 60 * time.Second
	DefaultHealthMaxTargets   = 8
	DefaultMetricsRetention   = 168 * time.Hour
	DefaultDNSInterval        = 300 * time.Second
	DefaultDNSRetention       = 720 * time.Hour
	DefaultSpeedInterval      = 1800 * time.Second
	DefaultSpeedURL           = "http://mirrors.aliyun.com/ubuntu/ls-lR.gz"
	DefaultSpeedBytes         = int64(5000000)
	DefaultSpeedTimeout       = 20 * time.Second
	DefaultSpeedUploadURL     = "https://speed.cloudflare.com/__up"
	DefaultSpeedUploadBytes   = int64(5000000)
	DefaultSpeedUploadTimeout = 20 * time.Second
	DefaultIPv6Interval       = 600 * time.Second
	DefaultIPv6Retention      = 720 * time.Hour
	// DefaultDNSDomains are the DNS test domains.
	DefaultDNSDomains = "www.baidu.com,goproxy.cn,github.com,registry-1.docker.io"

	// Phase 3 webhook defaults.
	DefaultWebhookTimeout = 5 * time.Second
	DefaultWebhookQueue   = 256
	MaxWebhookQueue       = 4096

	// SSH client / site login defaults.
	DefaultSessionTTL = 720 * time.Hour // 30 days (LANTERN_SESSION_TTL)
)

// Config is the resolved runtime configuration.
type Config struct {
	// Addr is the HTTP listen address (LANTERN_ADDR). Default ":18080"
	// (80/443 are used by traefik and 2080 by totoro-panel on x99).
	Addr string
	// DBPath is the SQLite database file path (LANTERN_DB).
	// Default "./data/lantern.db"; containers set LANTERN_DB=/data/lantern.db.
	DBPath string
	// DataDir is where LANtern keeps non-DB state such as config (LANTERN_DATA_DIR).
	DataDir string

	// Iface overrides the auto-detected LAN interface (LANTERN_IFACE).
	Iface string
	// Subnet overrides the LAN subnet derived from the interface (LANTERN_SUBNET).
	Subnet string
	// ProbeInterval is the liveness probe round period (LANTERN_PROBE_INTERVAL,
	// Go duration like "45s" or a plain number of seconds). Default 45s.
	ProbeInterval time.Duration
	// ProbeTimeout is the per-host probe timeout (LANTERN_PROBE_TIMEOUT).
	// Default 1s.
	ProbeTimeout time.Duration
	// TCPProbePorts are the fallback TCP ports tried for hosts that do not
	// answer ICMP (LANTERN_PROBE_PORTS, comma separated). Default
	// 80,443,22,445,62078.
	TCPProbePorts []int
	// ScanWindow is how long active mDNS/SSDP queries listen for replies
	// (LANTERN_SCAN_WINDOW). Default 3s.
	ScanWindow time.Duration
	// ScanInterval is the periodic full discovery scan period
	// (LANTERN_SCAN_INTERVAL). Default 1h; "0"/"off" disables the periodic
	// scan; clamped to 1m..24h.
	ScanInterval time.Duration
	// FastProbeInterval is the short probe interval for devices that went
	// offline within RecentOfflineWindow (LANTERN_FAST_PROBE_INTERVAL).
	// Default 5s; "0"/"off" disables fast probing; clamped to 1s..60s.
	FastProbeInterval time.Duration
	// RecentOfflineWindow is how long after going offline a device is still
	// probed by the fast loop (LANTERN_RECENT_OFFLINE_WINDOW). Default 5m;
	// "0"/"off" disables fast probing; clamped to 10s..1h.
	RecentOfflineWindow time.Duration
	// UPnPInterval is the UPnP reconcile / keep-alive / rebuild period
	// (LANTERN_UPNP_INTERVAL). Default 60s, clamped to 15s..10m.
	UPnPInterval time.Duration
	// PublicIPInterval is the public-IP poll period (LANTERN_PUBLIC_IP_INTERVAL).
	// Default 60s; "0" disables public-IP monitoring; values below 15s are
	// clamped to 15s.
	PublicIPInterval time.Duration
	// UPnPDisabled disables UPnP entirely (LANTERN_UPNP_DISABLED=1).
	UPnPDisabled bool
	// UPnPOnlyLocalTargets rejects port mappings whose internal_ip is not
	// this host (LANTERN_UPNP_ONLY_LOCAL_TARGETS; default true). The home
	// Huawei modem only accepts local targets: AddPortMapping to another LAN
	// host returns UPnP 402 Invalid Args.
	UPnPOnlyLocalTargets bool
	// TailscaleMode is "auto" (default) or "off" (LANTERN_TAILSCALE).
	TailscaleMode string
	// TailscaleSocket is the tailscaled LocalAPI socket path
	// (LANTERN_TAILSCALE_SOCKET; default /var/run/tailscale/tailscaled.sock).
	TailscaleSocket string
	// TailscaleRefresh is the tailnet node sync period
	// (LANTERN_TAILSCALE_REFRESH; default 60s, clamped 10s..10m).
	TailscaleRefresh time.Duration
	// TailscaleWatch enables the real-time watch-ipn-bus stream
	// (LANTERN_TAILSCALE_WATCH; default true; polling still runs as a
	// fallback/reconcile).
	TailscaleWatch bool

	// --- Phase 2 metrics ---
	// HealthInterval is the network-health probe period (LANTERN_HEALTH_INTERVAL;
	// default 60s; "0" disables the periodic loop, manual check still works).
	HealthInterval time.Duration
	// HealthMaxTargets caps health targets including the gateway
	// (LANTERN_HEALTH_MAX_TARGETS; default 8).
	HealthMaxTargets int
	// MetricsRetention is how long health samples are kept
	// (LANTERN_METRICS_RETENTION; default 168h = 7 days).
	MetricsRetention time.Duration
	// DNSInterval is the DNS test period (LANTERN_DNS_INTERVAL; default 300s;
	// "0" disables periodic runs).
	DNSInterval time.Duration
	// DNSDomains are the domains tested (LANTERN_DNS_DOMAINS, comma separated).
	DNSDomains []string
	// DNSResolver is the optional resolver IP (LANTERN_DNS_RESOLVER); empty
	// uses the system resolver.
	DNSResolver string
	// DNSRetention is how long DNS samples are kept (LANTERN_DNS_RETENTION;
	// default 720h = 30 days).
	DNSRetention time.Duration
	// SpeedInterval is the speed test period (LANTERN_SPEED_INTERVAL; default
	// 1800s; "0" disables).
	SpeedInterval time.Duration
	// SpeedURL is the download URL (LANTERN_SPEED_URL).
	SpeedURL string
	// SpeedBytes is the maximum bytes downloaded per test (LANTERN_SPEED_BYTES).
	SpeedBytes int64
	// SpeedTimeout is the overall speed test timeout (LANTERN_SPEED_TIMEOUT).
	SpeedTimeout time.Duration
	// SpeedUploadURL is the upload endpoint (LANTERN_SPEED_UPLOAD_URL; default
	// https://speed.cloudflare.com/__up). Explicitly setting the environment
	// variable to the empty string disables upload tests.
	SpeedUploadURL string
	// SpeedUploadBytes is the number of bytes uploaded per test
	// (LANTERN_SPEED_UPLOAD_BYTES; default 5000000, max 1<<30).
	SpeedUploadBytes int64
	// SpeedUploadTimeout is the overall upload request timeout
	// (LANTERN_SPEED_UPLOAD_TIMEOUT; default follows SpeedTimeout, clamped
	// 1s..5m).
	SpeedUploadTimeout time.Duration
	// IPv6Interval is the IPv6 snapshot period (LANTERN_IPV6_INTERVAL; default
	// 600s; "0" disables periodic snapshots).
	IPv6Interval time.Duration
	// IPv6Retention is how long historical IPv6 snapshots are kept
	// (LANTERN_IPV6_RETENTION; default 720h = 30 days).
	IPv6Retention time.Duration
	// --- Phase 3 webhooks / exposure ---
	// WebhookHTTPTimeout is the per-attempt delivery timeout
	// (LANTERN_WEBHOOK_TIMEOUT; default 5s, clamped 1s..30s).
	WebhookHTTPTimeout time.Duration
	// WebhookQueueSize is the async delivery queue capacity
	// (LANTERN_WEBHOOK_QUEUE; default 256, clamped 16..4096).
	WebhookQueueSize int
	// WebhookRetryDelays is the retry backoff schedule
	// (LANTERN_WEBHOOK_RETRY, comma-separated Go durations; default 10s,60s,300s).
	WebhookRetryDelays []time.Duration
	// ExposureProbeURL, when set (LANTERN_EXPOSURE_PROBE_URL), is GET by the
	// exposure self-check (3s timeout, no redirects) to hint external
	// reachability. Empty = no outbound request at all.
	ExposureProbeURL string
	// FingerprintPorts are extra TCP ports for device fingerprinting / quick
	// service rescans (LANTERN_FINGERPRINT_PORTS, comma-separated ports or
	// ranges like "3000,8080,9000-9010"). They are merged on top of
	// scanner.DefaultFingerprintPorts and the "fingerprint_ports" setting.
	FingerprintPorts []int
	// SessionTTL is the login session lifetime (LANTERN_SESSION_TTL; Go
	// duration or seconds; default 720h = 30 days). Sliding renewal extends
	// sessions once less than half the TTL remains.
	SessionTTL time.Duration
	// AuthReset wipes the admin account, every session and all saved SSH
	// credentials once at startup (LANTERN_AUTH_RESET=1); the next visit sets
	// a new admin password. Used when the password is forgotten.
	AuthReset bool
	// Warnings collects non-fatal configuration problems noticed at load time.
	Warnings []string
}

// Load reads configuration from the process environment. Invalid values fall
// back to defaults and are reported in Config.Warnings rather than aborting
// startup.
func Load() Config {
	db := envOr("LANTERN_DB", "./data/lantern.db")
	cfg := Config{
		Addr:                 envOr("LANTERN_ADDR", DefaultAddr),
		DBPath:               db,
		Iface:                strings.TrimSpace(os.Getenv("LANTERN_IFACE")),
		Subnet:               strings.TrimSpace(os.Getenv("LANTERN_SUBNET")),
		ProbeInterval:        DefaultProbeInterval,
		ProbeTimeout:         DefaultProbeTimeout,
		ScanWindow:           DefaultScanWindow,
		ScanInterval:         DefaultScanInterval,
		FastProbeInterval:    DefaultFastProbeInterval,
		RecentOfflineWindow:  DefaultRecentOfflineWindow,
		UPnPInterval:         DefaultUPnPInterval,
		PublicIPInterval:     DefaultPublicIPInterval,
		UPnPOnlyLocalTargets: true,
	}
	// Default the data dir to the DB file's directory so that mounting /data
	// catches everything LANtern persists.
	if dir := os.Getenv("LANTERN_DATA_DIR"); dir != "" {
		cfg.DataDir = dir
	} else if i := strings.LastIndex(db, "/"); i > 0 {
		cfg.DataDir = db[:i]
	} else {
		cfg.DataDir = "."
	}

	if raw := strings.TrimSpace(os.Getenv("LANTERN_PROBE_INTERVAL")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			cfg.ProbeInterval = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_PROBE_INTERVAL %q; using %s", raw, DefaultProbeInterval))
		}
	}
	// Keep the probe interval in a sane range: 30-60s is the product target,
	// allow 5s..10m for testing/tuning.
	if cfg.ProbeInterval < 5*time.Second {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_PROBE_INTERVAL %s too small; clamping to 5s", cfg.ProbeInterval))
		cfg.ProbeInterval = 5 * time.Second
	}
	if cfg.ProbeInterval > 10*time.Minute {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_PROBE_INTERVAL %s too large; clamping to 10m", cfg.ProbeInterval))
		cfg.ProbeInterval = 10 * time.Minute
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_PROBE_TIMEOUT")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			cfg.ProbeTimeout = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_PROBE_TIMEOUT %q; using %s", raw, DefaultProbeTimeout))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_SCAN_WINDOW")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			cfg.ScanWindow = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_SCAN_WINDOW %q; using %s", raw, DefaultScanWindow))
		}
	}
	if cfg.ScanWindow < 500*time.Millisecond {
		cfg.ScanWindow = 500 * time.Millisecond
	}
	if cfg.ScanWindow > 30*time.Second {
		cfg.ScanWindow = 30 * time.Second
	}

	// Periodic full scan interval: "0"/"0s"/"off" disables; otherwise
	// clamped to 1m..24h; invalid values fall back to the 1h default.
	if raw := strings.TrimSpace(os.Getenv("LANTERN_SCAN_INTERVAL")); raw != "" {
		lower := strings.ToLower(raw)
		if lower == "0" || lower == "0s" || lower == "off" {
			cfg.ScanInterval = 0
		} else if d, err := ParseDuration(raw); err == nil && d > 0 {
			if d < MinScanInterval {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_SCAN_INTERVAL %s too small; clamping to %s", d, MinScanInterval))
				d = MinScanInterval
			}
			if d > MaxScanInterval {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_SCAN_INTERVAL %s too large; clamping to %s", d, MaxScanInterval))
				d = MaxScanInterval
			}
			cfg.ScanInterval = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_SCAN_INTERVAL %q; using %s", raw, DefaultScanInterval))
		}
	}

	// Fast probe interval for recently offline devices: "0"/"0s"/"off"
	// disables; clamped to 1s..60s; invalid falls back to default 5s.
	if raw := strings.TrimSpace(os.Getenv("LANTERN_FAST_PROBE_INTERVAL")); raw != "" {
		lower := strings.ToLower(raw)
		if lower == "0" || lower == "0s" || lower == "off" {
			cfg.FastProbeInterval = 0
		} else if d, err := ParseDuration(raw); err == nil && d > 0 {
			if d < MinFastProbeInterval {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_FAST_PROBE_INTERVAL %s too small; clamping to %s", d, MinFastProbeInterval))
				d = MinFastProbeInterval
			}
			if d > MaxFastProbeInterval {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_FAST_PROBE_INTERVAL %s too large; clamping to %s", d, MaxFastProbeInterval))
				d = MaxFastProbeInterval
			}
			cfg.FastProbeInterval = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_FAST_PROBE_INTERVAL %q; using %s", raw, DefaultFastProbeInterval))
		}
	}
	// Recent offline window: "0"/"0s"/"off" disables fast probing; clamped
	// to 10s..1h; invalid falls back to default 5m.
	if raw := strings.TrimSpace(os.Getenv("LANTERN_RECENT_OFFLINE_WINDOW")); raw != "" {
		lower := strings.ToLower(raw)
		if lower == "0" || lower == "0s" || lower == "off" {
			cfg.RecentOfflineWindow = 0
		} else if d, err := ParseDuration(raw); err == nil && d > 0 {
			if d < MinRecentOfflineWindow {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_RECENT_OFFLINE_WINDOW %s too small; clamping to %s", d, MinRecentOfflineWindow))
				d = MinRecentOfflineWindow
			}
			if d > MaxRecentOfflineWindow {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_RECENT_OFFLINE_WINDOW %s too large; clamping to %s", d, MaxRecentOfflineWindow))
				d = MaxRecentOfflineWindow
			}
			cfg.RecentOfflineWindow = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_RECENT_OFFLINE_WINDOW %q; using %s", raw, DefaultRecentOfflineWindow))
		}
	}

	portsRaw := envOr("LANTERN_PROBE_PORTS", DefaultProbePorts)
	ports, err := ParsePortList(portsRaw)
	if err != nil {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_PROBE_PORTS %q: %v; using %s", portsRaw, err, DefaultProbePorts))
		ports, _ = ParsePortList(DefaultProbePorts)
	}
	cfg.TCPProbePorts = ports

	if raw := strings.TrimSpace(os.Getenv("LANTERN_UPNP_INTERVAL")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			cfg.UPnPInterval = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_UPNP_INTERVAL %q; using %s", raw, DefaultUPnPInterval))
		}
	}
	if cfg.UPnPInterval < 15*time.Second {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_UPNP_INTERVAL %s too small; clamping to 15s", cfg.UPnPInterval))
		cfg.UPnPInterval = 15 * time.Second
	}
	if cfg.UPnPInterval > 10*time.Minute {
		cfg.UPnPInterval = 10 * time.Minute
	}

	// Public IP interval: "0" (or 0s) disables; otherwise >= 15s, default 60s.
	if raw := strings.TrimSpace(os.Getenv("LANTERN_PUBLIC_IP_INTERVAL")); raw != "" {
		if raw == "0" || raw == "0s" {
			cfg.PublicIPInterval = 0
		} else if d, err := ParseDuration(raw); err == nil && d > 0 {
			if d < MinPublicIPInterval {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_PUBLIC_IP_INTERVAL %s too small; clamping to %s", d, MinPublicIPInterval))
				d = MinPublicIPInterval
			}
			if d > 24*time.Hour {
				d = 24 * time.Hour
			}
			cfg.PublicIPInterval = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_PUBLIC_IP_INTERVAL %q; using %s", raw, DefaultPublicIPInterval))
		}
	}
	cfg.UPnPDisabled = os.Getenv("LANTERN_UPNP_DISABLED") == "1"
	if raw, ok := os.LookupEnv("LANTERN_UPNP_ONLY_LOCAL_TARGETS"); ok && strings.TrimSpace(raw) != "" {
		switch strings.ToLower(strings.TrimSpace(raw)) {
		case "0", "false", "off", "no", "disabled":
			cfg.UPnPOnlyLocalTargets = false
		case "1", "true", "on", "yes", "enabled":
			cfg.UPnPOnlyLocalTargets = true
		default:
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_UPNP_ONLY_LOCAL_TARGETS %q; using true", raw))
		}
	}

	// Tailscale tailnet discovery: optional enhancement, never affects
	// degraded mode. "auto" (default) uses the LocalAPI socket when
	// available; "off" (or 0/false/disabled) disables it.
	cfg.TailscaleMode = DefaultTailscaleMode
	cfg.TailscaleSocket = DefaultTailscaleSocket
	cfg.TailscaleRefresh = DefaultTailscaleRefresh
	cfg.TailscaleWatch = true
	if raw := strings.ToLower(strings.TrimSpace(os.Getenv("LANTERN_TAILSCALE"))); raw != "" {
		switch raw {
		case "off", "0", "false", "disabled", "no":
			cfg.TailscaleMode = "off"
		case "auto", "on", "1", "true", "enabled", "yes":
			cfg.TailscaleMode = "auto"
		default:
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_TAILSCALE %q; using %s", raw, DefaultTailscaleMode))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_TAILSCALE_SOCKET")); raw != "" {
		cfg.TailscaleSocket = raw
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_TAILSCALE_REFRESH")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			if d < 10*time.Second {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_TAILSCALE_REFRESH %s too small; clamping to 10s", d))
				d = 10 * time.Second
			}
			if d > 10*time.Minute {
				d = 10 * time.Minute
			}
			cfg.TailscaleRefresh = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_TAILSCALE_REFRESH %q; using %s", raw, DefaultTailscaleRefresh))
		}
	}
	if raw := strings.ToLower(strings.TrimSpace(os.Getenv("LANTERN_TAILSCALE_WATCH"))); raw != "" {
		switch raw {
		case "0", "false", "off", "no", "disabled":
			cfg.TailscaleWatch = false
		case "auto", "on", "1", "true", "enabled", "yes":
			cfg.TailscaleWatch = true
		default:
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_TAILSCALE_WATCH %q; using true", raw))
		}
	}
	cfg.loadMetrics()
	cfg.loadPhase3()
	cfg.loadServiceCatalog()
	cfg.loadAuth()
	return cfg
}

// loadAuth reads the SSH login environment variables: LANTERN_SESSION_TTL and
// LANTERN_AUTH_RESET.
func (cfg *Config) loadAuth() {
	cfg.SessionTTL = DefaultSessionTTL
	if raw := strings.TrimSpace(os.Getenv("LANTERN_SESSION_TTL")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			if d < time.Hour {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_SESSION_TTL %s too small; clamping to 1h", d))
				d = time.Hour
			}
			if d > 8760*time.Hour {
				d = 8760 * time.Hour
			}
			cfg.SessionTTL = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_SESSION_TTL %q; using %s", raw, DefaultSessionTTL))
		}
	}
	cfg.AuthReset = os.Getenv("LANTERN_AUTH_RESET") == "1"
}

// loadServiceCatalog reads the service catalog / rescan environment variables
// (LANTERN_FINGERPRINT_PORTS). Invalid tokens are skipped with a warning; the
// valid ports / ranges are kept.
func (cfg *Config) loadServiceCatalog() {
	raw := strings.TrimSpace(os.Getenv("LANTERN_FINGERPRINT_PORTS"))
	if raw == "" {
		return
	}
	ports, warns := scanner.ParsePortSpec(raw, scanner.MaxPortSpecEntries)
	for _, w := range warns {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("LANTERN_FINGERPRINT_PORTS: %s", w))
	}
	cfg.FingerprintPorts = ports
}

// loadPhase3 reads the Phase 3 environment variables (webhook delivery and
// the optional exposure probe URL).
func (cfg *Config) loadPhase3() {
	cfg.WebhookHTTPTimeout = DefaultWebhookTimeout
	cfg.WebhookQueueSize = DefaultWebhookQueue
	cfg.WebhookRetryDelays = []time.Duration{10 * time.Second, 60 * time.Second, 300 * time.Second}
	cfg.ExposureProbeURL = strings.TrimSpace(os.Getenv("LANTERN_EXPOSURE_PROBE_URL"))
	if raw := strings.TrimSpace(os.Getenv("LANTERN_WEBHOOK_TIMEOUT")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			if d < time.Second {
				d = time.Second
			}
			if d > 30*time.Second {
				d = 30 * time.Second
			}
			cfg.WebhookHTTPTimeout = d
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_WEBHOOK_TIMEOUT %q; using %s", raw, DefaultWebhookTimeout))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_WEBHOOK_QUEUE")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 16 && n <= MaxWebhookQueue {
			cfg.WebhookQueueSize = n
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_WEBHOOK_QUEUE %q; using %d", raw, DefaultWebhookQueue))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_WEBHOOK_RETRY")); raw != "" {
		if raw == "0" || raw == "none" || raw == "off" {
			cfg.WebhookRetryDelays = []time.Duration{}
		} else {
			var delays []time.Duration
			ok := true
			for _, part := range strings.Split(raw, ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				d, err := ParseDuration(part)
				if err != nil {
					ok = false
					break
				}
				delays = append(delays, d)
			}
			if ok && len(delays) > 0 && len(delays) <= 6 {
				cfg.WebhookRetryDelays = delays
			} else {
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_WEBHOOK_RETRY %q; using 10s,60s,300s", raw))
			}
		}
	}
}

// loadMetrics reads the Phase 2 observability environment variables. Zero
// disables periodic loops for the interval knobs.
func (cfg *Config) loadMetrics() {
	cfg.HealthInterval = DefaultHealthInterval
	cfg.HealthMaxTargets = DefaultHealthMaxTargets
	cfg.MetricsRetention = DefaultMetricsRetention
	cfg.DNSInterval = DefaultDNSInterval
	cfg.DNSDomains = splitCSV(envOr("LANTERN_DNS_DOMAINS", DefaultDNSDomains))
	cfg.DNSResolver = strings.TrimSpace(os.Getenv("LANTERN_DNS_RESOLVER"))
	cfg.DNSRetention = DefaultDNSRetention
	cfg.SpeedInterval = DefaultSpeedInterval
	cfg.SpeedURL = envOr("LANTERN_SPEED_URL", DefaultSpeedURL)
	cfg.SpeedBytes = DefaultSpeedBytes
	cfg.SpeedTimeout = DefaultSpeedTimeout
	// Upload URL: unset -> default; explicitly empty -> uploads disabled.
	if raw, present := os.LookupEnv("LANTERN_SPEED_UPLOAD_URL"); present {
		cfg.SpeedUploadURL = strings.TrimSpace(raw)
	} else {
		cfg.SpeedUploadURL = DefaultSpeedUploadURL
	}
	cfg.SpeedUploadBytes = DefaultSpeedUploadBytes
	cfg.SpeedUploadTimeout = DefaultSpeedUploadTimeout
	cfg.IPv6Interval = DefaultIPv6Interval
	cfg.IPv6Retention = DefaultIPv6Retention

	loadZeroable := func(key string, dst *time.Duration, def time.Duration) {
		raw := strings.TrimSpace(os.Getenv(key))
		if raw == "" {
			return
		}
		if raw == "0" || raw == "0s" {
			*dst = 0
			return
		}
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			*dst = d
			return
		}
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid %s %q; using %s", key, raw, def))
	}
	loadZeroable("LANTERN_HEALTH_INTERVAL", &cfg.HealthInterval, DefaultHealthInterval)
	loadZeroable("LANTERN_DNS_INTERVAL", &cfg.DNSInterval, DefaultDNSInterval)
	loadZeroable("LANTERN_SPEED_INTERVAL", &cfg.SpeedInterval, DefaultSpeedInterval)
	loadZeroable("LANTERN_IPV6_INTERVAL", &cfg.IPv6Interval, DefaultIPv6Interval)
	for key, dst := range map[string]*time.Duration{
		"LANTERN_METRICS_RETENTION": &cfg.MetricsRetention,
		"LANTERN_DNS_RETENTION":     &cfg.DNSRetention,
		"LANTERN_IPV6_RETENTION":    &cfg.IPv6Retention,
	} {
		if raw := strings.TrimSpace(os.Getenv(key)); raw != "" {
			if d, err := ParseDuration(raw); err == nil && d > 0 {
				*dst = d
			} else {
				def := DefaultMetricsRetention
				switch key {
				case "LANTERN_DNS_RETENTION":
					def = DefaultDNSRetention
				case "LANTERN_IPV6_RETENTION":
					def = DefaultIPv6Retention
				}
				cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid %s %q; using %s", key, raw, def))
			}
		}
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_HEALTH_MAX_TARGETS")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n <= 64 {
			cfg.HealthMaxTargets = n
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_HEALTH_MAX_TARGETS %q; using %d", raw, DefaultHealthMaxTargets))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_SPEED_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 && n <= 1<<30 {
			cfg.SpeedBytes = n
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_SPEED_BYTES %q; using %d", raw, DefaultSpeedBytes))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_SPEED_TIMEOUT")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			cfg.SpeedTimeout = clampDuration(d, time.Second, 5*time.Minute)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_SPEED_TIMEOUT %q; using %s", raw, DefaultSpeedTimeout))
		}
	}
	// The upload timeout follows LANTERN_SPEED_TIMEOUT unless overridden.
	cfg.SpeedUploadTimeout = cfg.SpeedTimeout
	if raw := strings.TrimSpace(os.Getenv("LANTERN_SPEED_UPLOAD_TIMEOUT")); raw != "" {
		if d, err := ParseDuration(raw); err == nil && d > 0 {
			cfg.SpeedUploadTimeout = clampDuration(d, time.Second, 5*time.Minute)
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_SPEED_UPLOAD_TIMEOUT %q; using %s", raw, cfg.SpeedTimeout))
		}
	}
	if raw := strings.TrimSpace(os.Getenv("LANTERN_SPEED_UPLOAD_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 && n <= 1<<30 {
			cfg.SpeedUploadBytes = n
		} else {
			cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("invalid LANTERN_SPEED_UPLOAD_BYTES %q; using %d", raw, DefaultSpeedUploadBytes))
		}
	}
	if len(cfg.DNSDomains) == 0 {
		cfg.DNSDomains = splitCSV(DefaultDNSDomains)
	}
}

func splitCSV(raw string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" || seen[part] {
			continue
		}
		seen[part] = true
		out = append(out, part)
	}
	return out
}

// ParseDuration accepts a Go duration ("45s", "1m") or a plain integer number
// of seconds ("45").
func ParseDuration(raw string) (time.Duration, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if n, err := strconv.Atoi(raw); err == nil {
		if n <= 0 {
			return 0, fmt.Errorf("duration must be positive")
		}
		return time.Duration(n) * time.Second, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, fmt.Errorf("duration must be positive")
	}
	return d, nil
}

// ParsePortList parses a comma-separated list of TCP ports.
func ParsePortList(raw string) ([]int, error) {
	var out []int
	seen := map[int]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		n, err := strconv.Atoi(part)
		if err != nil || n <= 0 || n > 65535 {
			return nil, fmt.Errorf("invalid port %q", part)
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no ports")
	}
	return out, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// clampDuration bounds d to [lo, hi].
func clampDuration(d, lo, hi time.Duration) time.Duration {
	if d < lo {
		return lo
	}
	if d > hi {
		return hi
	}
	return d
}
