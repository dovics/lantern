package config

import (
	"testing"
	"time"
)

func TestSessionTTLAndAuthResetConfig(t *testing.T) {
	cfg := Load()
	if cfg.SessionTTL != DefaultSessionTTL || cfg.AuthReset {
		t.Fatalf("defaults: ttl=%v reset=%v", cfg.SessionTTL, cfg.AuthReset)
	}
	t.Setenv("LANTERN_SESSION_TTL", "12h")
	t.Setenv("LANTERN_AUTH_RESET", "1")
	cfg = Load()
	if cfg.SessionTTL != 12*time.Hour || !cfg.AuthReset {
		t.Errorf("custom: ttl=%v reset=%v", cfg.SessionTTL, cfg.AuthReset)
	}
	// Plain seconds accepted.
	t.Setenv("LANTERN_SESSION_TTL", "3600")
	cfg = Load()
	if cfg.SessionTTL != time.Hour {
		t.Errorf("seconds ttl = %v", cfg.SessionTTL)
	}
	// Too small clamps to 1h with a warning.
	t.Setenv("LANTERN_SESSION_TTL", "10m")
	cfg = Load()
	if cfg.SessionTTL != time.Hour {
		t.Errorf("clamped ttl = %v", cfg.SessionTTL)
	}
	// Invalid falls back to default with a warning.
	t.Setenv("LANTERN_SESSION_TTL", "nope")
	cfg = Load()
	if cfg.SessionTTL != DefaultSessionTTL {
		t.Errorf("invalid ttl = %v", cfg.SessionTTL)
	}
	found := false
	for _, w := range cfg.Warnings {
		if len(w) > 0 && (contains(w, "LANTERN_SESSION_TTL")) {
			found = true
		}
	}
	if !found {
		t.Errorf("missing warning for invalid TTL: %v", cfg.Warnings)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
