// Package monitor owns the liveness probe scheduler, online history and
// public IP / DDNS tracking. Phase 1 will implement these on top of scanner
// and upnp; this file only holds the placeholder types and interfaces.
package monitor

import (
	"context"
	"time"
)

// ProbeResult is the outcome of a single liveness probe against one host.
type ProbeResult struct {
	IP        string        `json:"ip"`
	Online    bool          `json:"online"`
	RTT       time.Duration `json:"rtt"`
	CheckedAt time.Time     `json:"checked_at"`
}

// Prober checks whether a single host is reachable (ICMP / ARP single packet).
type Prober interface {
	Probe(ctx context.Context, ip string) (ProbeResult, error)
}

// NetworkStatus is the public-facing summary shown in the top bar.
type NetworkStatus struct {
	PublicIP  string    `json:"public_ip"`
	Online    bool      `json:"online"`
	CheckedAt time.Time `json:"checked_at"`
}

// Monitor schedules probes and emits online/offline transitions.
type Monitor interface {
	Start(ctx context.Context) error
	Status() NetworkStatus
}
