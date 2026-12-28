package config

import (
	"os"
	"testing"
	"time"
)

func TestSpeedUploadConfigDefaults(t *testing.T) {
	// Unset -> default Cloudflare upload endpoint, 5,000,000 bytes, timeout
	// following SpeedTimeout (20s default).
	for _, k := range []string{"LANTERN_SPEED_URL", "LANTERN_SPEED_BYTES", "LANTERN_SPEED_TIMEOUT",
		"LANTERN_SPEED_UPLOAD_URL", "LANTERN_SPEED_UPLOAD_BYTES", "LANTERN_SPEED_UPLOAD_TIMEOUT"} {
		t.Setenv(k, "") // mark as test-managed, then unset explicitly
	}
	for _, k := range []string{"LANTERN_SPEED_UPLOAD_URL", "LANTERN_SPEED_UPLOAD_BYTES", "LANTERN_SPEED_UPLOAD_TIMEOUT"} {
		if err := os.Unsetenv(k); err != nil {
			t.Fatal(err)
		}
	}
	cfg := Load()
	if cfg.SpeedUploadURL != DefaultSpeedUploadURL {
		t.Errorf("upload url default = %q", cfg.SpeedUploadURL)
	}
	if DefaultSpeedUploadURL != "https://speed.cloudflare.com/__up" {
		t.Errorf("DefaultSpeedUploadURL = %q", DefaultSpeedUploadURL)
	}
	if cfg.SpeedUploadBytes != 5000000 || cfg.SpeedUploadTimeout != 20*time.Second {
		t.Errorf("upload defaults: bytes=%d timeout=%s", cfg.SpeedUploadBytes, cfg.SpeedUploadTimeout)
	}
	if cfg.SpeedURL != "http://mirrors.aliyun.com/ubuntu/ls-lR.gz" {
		t.Errorf("download url default changed: %q", cfg.SpeedURL)
	}
}

func TestSpeedUploadConfigOverrides(t *testing.T) {
	t.Setenv("LANTERN_SPEED_TIMEOUT", "12s")
	t.Setenv("LANTERN_SPEED_UPLOAD_URL", " https://up.example.test/push ")
	t.Setenv("LANTERN_SPEED_UPLOAD_BYTES", "1048576")
	// No LANTERN_SPEED_UPLOAD_TIMEOUT: follows LANTERN_SPEED_TIMEOUT.
	_ = os.Unsetenv("LANTERN_SPEED_UPLOAD_TIMEOUT")
	cfg := Load()
	if cfg.SpeedUploadURL != "https://up.example.test/push" || cfg.SpeedUploadBytes != 1048576 || cfg.SpeedUploadTimeout != 12*time.Second {
		t.Errorf("upload overrides: url=%q bytes=%d timeout=%s", cfg.SpeedUploadURL, cfg.SpeedUploadBytes, cfg.SpeedUploadTimeout)
	}
	// Explicit timeout overrides and is clamped to 1s..5m.
	t.Setenv("LANTERN_SPEED_UPLOAD_TIMEOUT", "100ms")
	if got := Load().SpeedUploadTimeout; got != time.Second {
		t.Errorf("upload timeout clamp low = %s", got)
	}
	t.Setenv("LANTERN_SPEED_UPLOAD_TIMEOUT", "10m")
	if got := Load().SpeedUploadTimeout; got != 5*time.Minute {
		t.Errorf("upload timeout clamp high = %s", got)
	}
	t.Setenv("LANTERN_SPEED_UPLOAD_TIMEOUT", "30s")
	if got := Load().SpeedUploadTimeout; got != 30*time.Second {
		t.Errorf("upload timeout override = %s", got)
	}
	// Invalid values warn and fall back.
	t.Setenv("LANTERN_SPEED_UPLOAD_BYTES", "0")
	cfg = Load()
	if cfg.SpeedUploadBytes != 5000000 || len(cfg.Warnings) == 0 {
		t.Errorf("invalid upload bytes: %d warnings=%v", cfg.SpeedUploadBytes, cfg.Warnings)
	}
	t.Setenv("LANTERN_SPEED_UPLOAD_BYTES", "99999999999") // > 1<<30
	if cfg := Load(); cfg.SpeedUploadBytes != 5000000 {
		t.Errorf("upload bytes over max = %d", cfg.SpeedUploadBytes)
	}
	t.Setenv("LANTERN_SPEED_UPLOAD_BYTES", "5000000")
	t.Setenv("LANTERN_SPEED_UPLOAD_TIMEOUT", "nope")
	if cfg := Load(); cfg.SpeedUploadTimeout != 12*time.Second {
		t.Errorf("invalid upload timeout should fall back to download timeout: %s", cfg.SpeedUploadTimeout)
	}
}

func TestSpeedUploadConfigEmptyDisables(t *testing.T) {
	t.Setenv("LANTERN_SPEED_UPLOAD_URL", "")
	cfg := Load()
	if cfg.SpeedUploadURL != "" {
		t.Errorf("explicit empty upload url should disable uploads, got %q", cfg.SpeedUploadURL)
	}
	t.Setenv("LANTERN_SPEED_UPLOAD_URL", "   ")
	if cfg := Load(); cfg.SpeedUploadURL != "" {
		t.Errorf("blank upload url should disable uploads, got %q", cfg.SpeedUploadURL)
	}
}
