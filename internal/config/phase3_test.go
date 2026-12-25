package config

import (
	"testing"
	"time"
)

func TestPhase3ConfigDefaults(t *testing.T) {
	cfg := Load()
	if cfg.WebhookHTTPTimeout != 5*time.Second || cfg.WebhookQueueSize != 256 {
		t.Errorf("webhook defaults: %+v", cfg)
	}
	if len(cfg.WebhookRetryDelays) != 3 || cfg.WebhookRetryDelays[0] != 10*time.Second ||
		cfg.WebhookRetryDelays[1] != 60*time.Second || cfg.WebhookRetryDelays[2] != 300*time.Second {
		t.Errorf("retry defaults = %v", cfg.WebhookRetryDelays)
	}
	if cfg.ExposureProbeURL != "" {
		t.Errorf("exposure probe default = %q", cfg.ExposureProbeURL)
	}
}

func TestPhase3ConfigOverridesAndWarnings(t *testing.T) {
	t.Setenv("LANTERN_WEBHOOK_TIMEOUT", "3s")
	t.Setenv("LANTERN_WEBHOOK_QUEUE", "64")
	t.Setenv("LANTERN_WEBHOOK_RETRY", "5s,30s")
	t.Setenv("LANTERN_EXPOSURE_PROBE_URL", " http://192.168.1.18:8080/echo ")
	cfg := Load()
	if cfg.WebhookHTTPTimeout != 3*time.Second || cfg.WebhookQueueSize != 64 {
		t.Errorf("overrides: %+v", cfg)
	}
	if len(cfg.WebhookRetryDelays) != 2 || cfg.WebhookRetryDelays[0] != 5*time.Second || cfg.WebhookRetryDelays[1] != 30*time.Second {
		t.Errorf("retry override = %v", cfg.WebhookRetryDelays)
	}
	if cfg.ExposureProbeURL != "http://192.168.1.18:8080/echo" {
		t.Errorf("probe url = %q", cfg.ExposureProbeURL)
	}
	// "0" disables retries; clamps apply to timeout; invalid values warn.
	t.Setenv("LANTERN_WEBHOOK_RETRY", "0")
	t.Setenv("LANTERN_WEBHOOK_TIMEOUT", "100ms")
	t.Setenv("LANTERN_WEBHOOK_QUEUE", "5")
	cfg = Load()
	if len(cfg.WebhookRetryDelays) != 0 {
		t.Errorf("retries not disabled: %v", cfg.WebhookRetryDelays)
	}
	if cfg.WebhookHTTPTimeout != time.Second {
		t.Errorf("timeout clamp = %s, want 1s", cfg.WebhookHTTPTimeout)
	}
	if cfg.WebhookQueueSize != 256 {
		t.Errorf("queue fallback = %d", cfg.WebhookQueueSize)
	}
	if len(cfg.Warnings) < 1 {
		t.Errorf("expected warnings: %v", cfg.Warnings)
	}
	t.Setenv("LANTERN_WEBHOOK_RETRY", "bogus")
	t.Setenv("LANTERN_WEBHOOK_TIMEOUT", "nope")
	cfg = Load()
	if len(cfg.WebhookRetryDelays) != 3 || cfg.WebhookHTTPTimeout != 5*time.Second {
		t.Errorf("invalid fallbacks: %+v", cfg)
	}
}
