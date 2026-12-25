package monitor

import "sync"

// AlertPolicy decides whether a newly discovered MAC should raise a
// new_device notification.
//
// Rules:
//   - During the startup baseline window (the first scan after process start)
//     every discovery is treated as known and never alerts. This avoids a
//     burst of false "new device" notifications after a restart, when the
//     scan rediscovers the whole LAN.
//   - A MAC already present in the database is known and never alerts.
//   - Otherwise a MAC alerts at most once per process lifetime (the caller
//     only asks on first insert, so this is a safety net).
type AlertPolicy struct {
	mu       sync.Mutex
	baseline bool
	alerted  map[string]bool
}

// NewAlertPolicy returns an empty policy (not in baseline, nothing alerted).
func NewAlertPolicy() *AlertPolicy {
	return &AlertPolicy{alerted: map[string]bool{}}
}

// BeginBaseline enters the startup baseline window: no new_device alerts are
// emitted until EndBaseline.
func (p *AlertPolicy) BeginBaseline() {
	p.mu.Lock()
	p.baseline = true
	p.mu.Unlock()
}

// EndBaseline closes the startup baseline window. Devices inserted while the
// baseline was active stay in the database as known devices.
func (p *AlertPolicy) EndBaseline() {
	p.mu.Lock()
	p.baseline = false
	p.mu.Unlock()
}

// InBaseline reports whether the baseline window is active.
func (p *AlertPolicy) InBaseline() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.baseline
}

// ShouldAlert reports whether a discovery of mac should raise a notification.
// known means the device already existed in the database before this
// observation. The first MAC that passes the checks is remembered so a
// duplicate call returns false.
func (p *AlertPolicy) ShouldAlert(mac string, known bool) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.baseline || known {
		return false
	}
	if p.alerted[mac] {
		return false
	}
	p.alerted[mac] = true
	return true
}

// Forget clears the alerted memory for a MAC (used when a device is deleted so
// that a later rejoining device can alert again).
func (p *AlertPolicy) Forget(mac string) {
	p.mu.Lock()
	delete(p.alerted, mac)
	p.mu.Unlock()
}
