package config

import (
	"testing"
	"time"
)

func TestScanIntervalDefaults(t *testing.T) {
	t.Setenv("LANTERN_SCAN_INTERVAL", "")
	cfg := Load()
	if cfg.ScanInterval != DefaultScanInterval || DefaultScanInterval != time.Hour {
		t.Fatalf("ScanInterval default = %s, want 1h", cfg.ScanInterval)
	}
}

func TestScanIntervalOverrides(t *testing.T) {
	t.Setenv("LANTERN_SCAN_INTERVAL", "30m")
	cfg := Load()
	if cfg.ScanInterval != 30*time.Minute {
		t.Fatalf("ScanInterval = %s, want 30m", cfg.ScanInterval)
	}
	// Plain integer seconds is accepted like other duration knobs.
	t.Setenv("LANTERN_SCAN_INTERVAL", "7200")
	cfg = Load()
	if cfg.ScanInterval != 2*time.Hour {
		t.Fatalf("ScanInterval = %s, want 2h", cfg.ScanInterval)
	}
}

func TestScanIntervalDisable(t *testing.T) {
	for _, raw := range []string{"0", "0s", "off", "OFF"} {
		t.Setenv("LANTERN_SCAN_INTERVAL", raw)
		cfg := Load()
		if cfg.ScanInterval != 0 {
			t.Errorf("LANTERN_SCAN_INTERVAL=%q: ScanInterval = %s, want 0 (disabled)", raw, cfg.ScanInterval)
		}
	}
}

func TestScanIntervalClamp(t *testing.T) {
	t.Setenv("LANTERN_SCAN_INTERVAL", "10s")
	cfg := Load()
	if cfg.ScanInterval != MinScanInterval {
		t.Errorf("small clamp: got %s, want %s", cfg.ScanInterval, MinScanInterval)
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected clamp warning for too-small interval")
	}
	t.Setenv("LANTERN_SCAN_INTERVAL", "72h")
	cfg = Load()
	if cfg.ScanInterval != MaxScanInterval {
		t.Errorf("large clamp: got %s, want %s", cfg.ScanInterval, MaxScanInterval)
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected clamp warning for too-large interval")
	}
}

func TestScanIntervalInvalidFallsBack(t *testing.T) {
	t.Setenv("LANTERN_SCAN_INTERVAL", "bogus")
	cfg := Load()
	if cfg.ScanInterval != DefaultScanInterval {
		t.Errorf("invalid fallback: got %s, want %s", cfg.ScanInterval, DefaultScanInterval)
	}
	if len(cfg.Warnings) == 0 {
		t.Error("expected invalid-value warning")
	}
}
