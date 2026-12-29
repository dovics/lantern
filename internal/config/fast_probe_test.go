package config

import (
	"testing"
	"time"
)

func TestFastProbeDefaults(t *testing.T) {
	t.Setenv("LANTERN_FAST_PROBE_INTERVAL", "")
	t.Setenv("LANTERN_RECENT_OFFLINE_WINDOW", "")
	cfg := Load()
	if cfg.FastProbeInterval != 5*time.Second {
		t.Fatalf("FastProbeInterval default = %s, want 5s", cfg.FastProbeInterval)
	}
	if cfg.RecentOfflineWindow != 5*time.Minute {
		t.Fatalf("RecentOfflineWindow default = %s, want 5m", cfg.RecentOfflineWindow)
	}
}

func TestFastProbeOverrides(t *testing.T) {
	t.Setenv("LANTERN_FAST_PROBE_INTERVAL", "3s")
	t.Setenv("LANTERN_RECENT_OFFLINE_WINDOW", "10m")
	cfg := Load()
	if cfg.FastProbeInterval != 3*time.Second {
		t.Fatalf("FastProbeInterval = %s, want 3s", cfg.FastProbeInterval)
	}
	if cfg.RecentOfflineWindow != 10*time.Minute {
		t.Fatalf("RecentOfflineWindow = %s, want 10m", cfg.RecentOfflineWindow)
	}
	// Plain seconds accepted.
	t.Setenv("LANTERN_FAST_PROBE_INTERVAL", "8")
	t.Setenv("LANTERN_RECENT_OFFLINE_WINDOW", "120")
	cfg = Load()
	if cfg.FastProbeInterval != 8*time.Second || cfg.RecentOfflineWindow != 2*time.Minute {
		t.Fatalf("seconds override: interval=%s window=%s", cfg.FastProbeInterval, cfg.RecentOfflineWindow)
	}
}

func TestFastProbeDisable(t *testing.T) {
	for _, raw := range []string{"0", "0s", "off", "OFF"} {
		t.Setenv("LANTERN_FAST_PROBE_INTERVAL", raw)
		cfg := Load()
		if cfg.FastProbeInterval != 0 {
			t.Errorf("LANTERN_FAST_PROBE_INTERVAL=%q: got %s, want 0", raw, cfg.FastProbeInterval)
		}
	}
	for _, raw := range []string{"0", "0s", "off", "Off"} {
		t.Setenv("LANTERN_RECENT_OFFLINE_WINDOW", raw)
		cfg := Load()
		if cfg.RecentOfflineWindow != 0 {
			t.Errorf("LANTERN_RECENT_OFFLINE_WINDOW=%q: got %s, want 0", raw, cfg.RecentOfflineWindow)
		}
	}
}

func TestFastProbeClampAndInvalid(t *testing.T) {
	t.Setenv("LANTERN_FAST_PROBE_INTERVAL", "100ms")
	cfg := Load()
	if cfg.FastProbeInterval != MinFastProbeInterval {
		t.Errorf("small clamp: got %s, want %s", cfg.FastProbeInterval, MinFastProbeInterval)
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected clamp warning")
	}
	t.Setenv("LANTERN_FAST_PROBE_INTERVAL", "5m")
	cfg = Load()
	if cfg.FastProbeInterval != MaxFastProbeInterval {
		t.Errorf("large clamp: got %s, want %s", cfg.FastProbeInterval, MaxFastProbeInterval)
	}
	t.Setenv("LANTERN_FAST_PROBE_INTERVAL", "bogus")
	cfg = Load()
	if cfg.FastProbeInterval != DefaultFastProbeInterval || len(cfg.Warnings) == 0 {
		t.Errorf("invalid fallback: got %s warnings=%v", cfg.FastProbeInterval, cfg.Warnings)
	}

	t.Setenv("LANTERN_RECENT_OFFLINE_WINDOW", "1s")
	cfg = Load()
	if cfg.RecentOfflineWindow != MinRecentOfflineWindow {
		t.Errorf("small window clamp: got %s, want %s", cfg.RecentOfflineWindow, MinRecentOfflineWindow)
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected clamp warning")
	}
	t.Setenv("LANTERN_RECENT_OFFLINE_WINDOW", "48h")
	cfg = Load()
	if cfg.RecentOfflineWindow != MaxRecentOfflineWindow {
		t.Errorf("large window clamp: got %s, want %s", cfg.RecentOfflineWindow, MaxRecentOfflineWindow)
	}
	t.Setenv("LANTERN_RECENT_OFFLINE_WINDOW", "bogus")
	cfg = Load()
	if cfg.RecentOfflineWindow != DefaultRecentOfflineWindow || len(cfg.Warnings) == 0 {
		t.Errorf("invalid window fallback: got %s warnings=%v", cfg.RecentOfflineWindow, cfg.Warnings)
	}
}
