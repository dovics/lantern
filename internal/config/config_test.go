package config

import (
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
	cfg := Load()
	if cfg.TailscaleMode != "auto" || cfg.TailscaleSocket != DefaultTailscaleSocket || cfg.TailscaleRefresh != 60*time.Second {
		t.Fatalf("tailscale defaults: %+v", cfg)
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
