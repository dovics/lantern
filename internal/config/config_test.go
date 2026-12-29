package config

import (
	"strings"
	"testing"
	"time"
)

func TestUPnPConfigDefaults(t *testing.T) {
	t.Setenv("LANTERN_UPNP_INTERVAL", "")
	t.Setenv("LANTERN_PUBLIC_IP_INTERVAL", "")
	t.Setenv("LANTERN_UPNP_DISABLED", "")
	cfg := Load()
	if cfg.UPnPInterval != 60*time.Second || cfg.PublicIPInterval != 60*time.Second || cfg.UPnPDisabled {
		t.Fatalf("defaults: %+v", cfg)
	}
}

func TestUPnPConfigOverrides(t *testing.T) {
	t.Setenv("LANTERN_UPNP_INTERVAL", "30s")
	t.Setenv("LANTERN_PUBLIC_IP_INTERVAL", "120")
	cfg := Load()
	if cfg.UPnPInterval != 30*time.Second || cfg.PublicIPInterval != 120*time.Second {
		t.Fatalf("overrides: %+v", cfg)
	}
}

func TestPublicIPIntervalClampAndDisable(t *testing.T) {
	t.Setenv("LANTERN_PUBLIC_IP_INTERVAL", "5s")
	cfg := Load()
	if cfg.PublicIPInterval != MinPublicIPInterval {
		t.Errorf("clamp: %s", cfg.PublicIPInterval)
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected clamp warning")
	}
	t.Setenv("LANTERN_PUBLIC_IP_INTERVAL", "0")
	cfg = Load()
	if cfg.PublicIPInterval != 0 {
		t.Errorf("0 should disable, got %s", cfg.PublicIPInterval)
	}
	t.Setenv("LANTERN_PUBLIC_IP_INTERVAL", "bogus")
	cfg = Load()
	if cfg.PublicIPInterval != DefaultPublicIPInterval {
		t.Errorf("invalid should fall back, got %s", cfg.PublicIPInterval)
	}
}

func TestUPnPIntervalClampAndDisabled(t *testing.T) {
	t.Setenv("LANTERN_UPNP_INTERVAL", "2s")
	cfg := Load()
	if cfg.UPnPInterval != 15*time.Second {
		t.Errorf("clamp: %s", cfg.UPnPInterval)
	}
	t.Setenv("LANTERN_UPNP_DISABLED", "1")
	cfg = Load()
	if !cfg.UPnPDisabled {
		t.Error("expected UPnPDisabled")
	}
}

func TestTailscaleConfigDefaults(t *testing.T) {
	t.Setenv("LANTERN_TAILSCALE", "")
	t.Setenv("LANTERN_TAILSCALE_SOCKET", "")
	t.Setenv("LANTERN_TAILSCALE_REFRESH", "")
	t.Setenv("LANTERN_TAILSCALE_WATCH", "")
	cfg := Load()
	if cfg.TailscaleMode != "auto" || cfg.TailscaleSocket != DefaultTailscaleSocket || cfg.TailscaleRefresh != 60*time.Second {
		t.Fatalf("tailscale defaults: %+v", cfg)
	}
	if !cfg.TailscaleWatch {
		t.Fatal("LANTERN_TAILSCALE_WATCH should default to true")
	}
}

func TestTailscaleConfigOverrides(t *testing.T) {
	t.Setenv("LANTERN_TAILSCALE", "off")
	t.Setenv("LANTERN_TAILSCALE_SOCKET", "/tmp/custom.sock")
	t.Setenv("LANTERN_TAILSCALE_REFRESH", "30s")
	cfg := Load()
	if cfg.TailscaleMode != "off" || cfg.TailscaleSocket != "/tmp/custom.sock" || cfg.TailscaleRefresh != 30*time.Second {
		t.Fatalf("tailscale overrides: %+v", cfg)
	}
	// Clamp small intervals and fall back on invalid values.
	t.Setenv("LANTERN_TAILSCALE", "bogus")
	t.Setenv("LANTERN_TAILSCALE_REFRESH", "2s")
	cfg = Load()
	if cfg.TailscaleMode != "auto" || cfg.TailscaleRefresh != 10*time.Second || len(cfg.Warnings) < 2 {
		t.Fatalf("tailscale clamp/fallback: %+v warnings=%v", cfg, cfg.Warnings)
	}
	t.Setenv("LANTERN_TAILSCALE_REFRESH", "bogus")
	cfg = Load()
	if cfg.TailscaleRefresh != DefaultTailscaleRefresh {
		t.Fatalf("invalid refresh fallback: %s", cfg.TailscaleRefresh)
	}
}

func TestTailscaleWatchConfig(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"", true},
		{"on", true},
		{"auto", true},
		{"1", true},
		{"true", true},
		{"ON", true},
		{"off", false},
		{"0", false},
		{"false", false},
		{"disabled", false},
	}
	for _, tc := range cases {
		t.Setenv("LANTERN_TAILSCALE_WATCH", tc.raw)
		cfg := Load()
		if cfg.TailscaleWatch != tc.want {
			t.Errorf("LANTERN_TAILSCALE_WATCH=%q -> %v, want %v", tc.raw, cfg.TailscaleWatch, tc.want)
		}
	}
	// Invalid value falls back to true with a warning.
	t.Setenv("LANTERN_TAILSCALE_WATCH", "bogus")
	cfg := Load()
	if !cfg.TailscaleWatch {
		t.Error("invalid LANTERN_TAILSCALE_WATCH should fall back to true")
	}
	found := false
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "LANTERN_TAILSCALE_WATCH") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected warning for invalid LANTERN_TAILSCALE_WATCH, got %v", cfg.Warnings)
	}
}

func TestUPnPOnlyLocalTargetsConfig(t *testing.T) {
	t.Setenv("LANTERN_UPNP_ONLY_LOCAL_TARGETS", "")
	cfg := Load()
	if !cfg.UPnPOnlyLocalTargets {
		t.Fatal("default must be true")
	}
	t.Setenv("LANTERN_UPNP_ONLY_LOCAL_TARGETS", "false")
	if cfg := Load(); cfg.UPnPOnlyLocalTargets {
		t.Error("false should disable")
	}
	t.Setenv("LANTERN_UPNP_ONLY_LOCAL_TARGETS", "0")
	if cfg := Load(); cfg.UPnPOnlyLocalTargets {
		t.Error("0 should disable")
	}
	t.Setenv("LANTERN_UPNP_ONLY_LOCAL_TARGETS", "bogus")
	cfg = Load()
	if !cfg.UPnPOnlyLocalTargets || len(cfg.Warnings) == 0 {
		t.Errorf("invalid should fall back to true with warning: %+v", cfg)
	}
}

func TestMetricsConfigDefaults(t *testing.T) {
	for _, k := range []string{"LANTERN_HEALTH_INTERVAL", "LANTERN_HEALTH_MAX_TARGETS", "LANTERN_METRICS_RETENTION",
		"LANTERN_DNS_INTERVAL", "LANTERN_DNS_DOMAINS", "LANTERN_DNS_RESOLVER", "LANTERN_DNS_RETENTION",
		"LANTERN_SPEED_INTERVAL", "LANTERN_SPEED_URL", "LANTERN_SPEED_BYTES", "LANTERN_SPEED_TIMEOUT",
		"LANTERN_IPV6_INTERVAL", "LANTERN_IPV6_RETENTION"} {
		t.Setenv(k, "")
	}
	cfg := Load()
	if cfg.HealthInterval != 60*time.Second || cfg.HealthMaxTargets != 8 || cfg.MetricsRetention != 168*time.Hour {
		t.Errorf("health defaults: interval=%s max=%d retention=%s", cfg.HealthInterval, cfg.HealthMaxTargets, cfg.MetricsRetention)
	}
	if cfg.DNSInterval != 300*time.Second || cfg.DNSRetention != 720*time.Hour || cfg.DNSResolver != "" {
		t.Errorf("dns defaults: %+v", cfg)
	}
	if len(cfg.DNSDomains) != 4 || cfg.DNSDomains[0] != "www.baidu.com" || cfg.DNSDomains[2] != "github.com" {
		t.Errorf("dns domains = %v", cfg.DNSDomains)
	}
	if cfg.SpeedInterval != 1800*time.Second || cfg.SpeedURL != DefaultSpeedURL || cfg.SpeedBytes != 5000000 || cfg.SpeedTimeout != 20*time.Second {
		t.Errorf("speed defaults: %s %s %d %s", cfg.SpeedInterval, cfg.SpeedURL, cfg.SpeedBytes, cfg.SpeedTimeout)
	}
	if cfg.IPv6Interval != 600*time.Second || cfg.IPv6Retention != 720*time.Hour {
		t.Errorf("ipv6 defaults: %s %s", cfg.IPv6Interval, cfg.IPv6Retention)
	}
	if len(cfg.Warnings) != 0 {
		t.Errorf("unexpected warnings: %v", cfg.Warnings)
	}
}

func TestMetricsConfigOverridesAndDisable(t *testing.T) {
	t.Setenv("LANTERN_HEALTH_INTERVAL", "30s")
	t.Setenv("LANTERN_HEALTH_MAX_TARGETS", "5")
	t.Setenv("LANTERN_METRICS_RETENTION", "48h")
	t.Setenv("LANTERN_DNS_INTERVAL", "0")
	t.Setenv("LANTERN_DNS_DOMAINS", "a.example, b.example,a.example,")
	t.Setenv("LANTERN_DNS_RESOLVER", "192.168.1.1")
	t.Setenv("LANTERN_DNS_RETENTION", "24h")
	t.Setenv("LANTERN_SPEED_INTERVAL", "0")
	t.Setenv("LANTERN_SPEED_URL", "https://example.test/file.bin")
	t.Setenv("LANTERN_SPEED_BYTES", "12345")
	t.Setenv("LANTERN_SPEED_TIMEOUT", "9s")
	t.Setenv("LANTERN_IPV6_INTERVAL", "120")
	t.Setenv("LANTERN_IPV6_RETENTION", "72h")
	cfg := Load()
	if cfg.HealthInterval != 30*time.Second || cfg.HealthMaxTargets != 5 || cfg.MetricsRetention != 48*time.Hour {
		t.Errorf("health overrides: %+v", cfg)
	}
	if cfg.DNSInterval != 0 || cfg.DNSResolver != "192.168.1.1" || cfg.DNSRetention != 24*time.Hour {
		t.Errorf("dns overrides: %+v", cfg)
	}
	if len(cfg.DNSDomains) != 2 || cfg.DNSDomains[0] != "a.example" || cfg.DNSDomains[1] != "b.example" {
		t.Errorf("dns domains = %v", cfg.DNSDomains)
	}
	if cfg.SpeedInterval != 0 || cfg.SpeedURL != "https://example.test/file.bin" || cfg.SpeedBytes != 12345 || cfg.SpeedTimeout != 9*time.Second {
		t.Errorf("speed overrides: %+v", cfg)
	}
	if cfg.IPv6Interval != 120*time.Second || cfg.IPv6Retention != 72*time.Hour {
		t.Errorf("ipv6 overrides: %+v", cfg)
	}
	// Invalid values fall back with warnings.
	t.Setenv("LANTERN_HEALTH_MAX_TARGETS", "0")
	t.Setenv("LANTERN_SPEED_BYTES", "abc")
	t.Setenv("LANTERN_DNS_INTERVAL", "nope")
	t.Setenv("LANTERN_SPEED_TIMEOUT", "100ms")
	t.Setenv("LANTERN_IPV6_INTERVAL", "-5")
	cfg = Load()
	if cfg.HealthMaxTargets != 8 || cfg.SpeedBytes != 5000000 || cfg.DNSInterval != 300*time.Second || cfg.SpeedTimeout != time.Second || cfg.IPv6Interval != 600*time.Second {
		t.Errorf("invalid fallbacks: %+v", cfg)
	}
	if len(cfg.Warnings) < 4 {
		t.Errorf("expected warnings for invalid values: %v", cfg.Warnings)
	}
	// Empty DNS domain list falls back to defaults.
	t.Setenv("LANTERN_DNS_DOMAINS", " , ")
	if c := Load(); len(c.DNSDomains) != 4 {
		t.Errorf("empty domains fallback = %v", c.DNSDomains)
	}
}
