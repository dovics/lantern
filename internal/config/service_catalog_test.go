package config

import (
	"reflect"
	"testing"
)

func TestLoadFingerprintPortsEnv(t *testing.T) {
	t.Setenv("LANTERN_FINGERPRINT_PORTS", "3000, 8080, 9000-9002, bogus, 70000, 50-10")
	cfg := Load()
	if !reflect.DeepEqual(cfg.FingerprintPorts, []int{3000, 8080, 9000, 9001, 9002}) {
		t.Errorf("FingerprintPorts = %v", cfg.FingerprintPorts)
	}
	if len(cfg.Warnings) != 3 {
		t.Errorf("warnings = %v, want 3 invalid tokens", cfg.Warnings)
	}
	t.Setenv("LANTERN_FINGERPRINT_PORTS", "")
	if cfg := Load(); len(cfg.FingerprintPorts) != 0 {
		t.Errorf("empty env FingerprintPorts = %v", cfg.FingerprintPorts)
	}
}
