package monitor

import (
	"fmt"
	"sync"
	"time"
)

// TrackerConfig tunes the online/offline debounce state machine.
type TrackerConfig struct {
	// OfflineThreshold is the number of consecutive missed rounds after which
	// an online device is marked offline. Default 2 (one miss is never enough,
	// because a single ARP/ICMP miss is common for sleeping Wi-Fi devices).
	OfflineThreshold int
	// Grace is the maximum time a device may go without positive confirmation
	// before it is marked offline. Default 3 probe intervals.
	Grace time.Duration
}

type trackState struct {
	online        bool
	misses        int
	lastConfirmed time.Time
	lastMaybe     time.Time
}

// Tracker is the pure debounce logic that turns per-round evidence
// (confirmed / maybe / missed) into online<->offline transitions. It has no
// I/O so it can be unit tested deterministically. Safe for concurrent use.
type Tracker struct {
	mu     sync.Mutex
	cfg    TrackerConfig
	states map[int64]*trackState
}

// NewTracker creates a tracker with sane defaults.
func NewTracker(cfg TrackerConfig) *Tracker {
	if cfg.OfflineThreshold <= 0 {
		cfg.OfflineThreshold = 2
	}
	if cfg.Grace <= 0 {
		cfg.Grace = 3 * time.Minute
	}
	return &Tracker{cfg: cfg, states: map[int64]*trackState{}}
}

// Config returns the effective configuration.
func (t *Tracker) Config() TrackerConfig { return t.cfg }

// Sync reconciles the tracker with the persisted device state. If the device
// is unknown to the tracker it is seeded; if the persisted online flag differs
// it is reset (miss counter cleared). A newer lastConfirmed is kept. This is
// called at the start of every probe round and before applying observations.
func (t *Tracker) Sync(id int64, online bool, lastConfirmed time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.states[id]
	if st == nil {
		t.states[id] = &trackState{online: online, lastConfirmed: lastConfirmed}
		return
	}
	if st.online != online {
		st.online = online
		st.misses = 0
	}
	if !lastConfirmed.IsZero() && lastConfirmed.After(st.lastConfirmed) {
		st.lastConfirmed = lastConfirmed
	}
}

// Confirm records positive proof that the device is reachable right now
// (ARP reply, ICMP/TCP reply, reachable neighbor entry, multicast packet).
// It returns true when the device transitioned offline -> online.
func (t *Tracker) Confirm(id int64, at time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.states[id]
	if st == nil {
		st = &trackState{}
		t.states[id] = st
	}
	st.lastConfirmed = at
	st.misses = 0
	if !st.online {
		st.online = true
		return true
	}
	return false
}

// Maybe records weak evidence (a STALE neighbor entry or a cached sighting).
// It refreshes the last-seen time but neither resets the miss counter nor
// changes online state.
func (t *Tracker) Maybe(id int64, at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.states[id]
	if st == nil {
		st = &trackState{}
		t.states[id] = st
	}
	if at.After(st.lastMaybe) {
		st.lastMaybe = at
	}
}

// Miss records a failed probe round for a device. It returns true and a
// human-readable reason when an online device transitioned to offline:
// either OfflineThreshold consecutive misses accumulated, or the grace period
// since the last confirmation elapsed. A single miss never flips the state.
func (t *Tracker) Miss(id int64, at time.Time) (bool, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st := t.states[id]
	if st == nil {
		st = &trackState{}
		t.states[id] = st
		return false, ""
	}
	st.misses++
	if !st.online {
		return false, ""
	}
	if st.misses >= t.cfg.OfflineThreshold {
		st.online = false
		return true, fmt.Sprintf("连续 %d 轮无响应", st.misses)
	}
	if !st.lastConfirmed.IsZero() && at.Sub(st.lastConfirmed) > t.cfg.Grace {
		st.online = false
		return true, fmt.Sprintf("超过宽限期（%s）未确认在线", t.cfg.Grace.Round(time.Second))
	}
	return false, ""
}

// Online reports the tracker's current view of a device.
func (t *Tracker) Online(id int64) (online bool, known bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	st, ok := t.states[id]
	if !ok {
		return false, false
	}
	return st.online, true
}

// Misses returns the consecutive miss counter for a device (tests/status).
func (t *Tracker) Misses(id int64) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	if st, ok := t.states[id]; ok {
		return st.misses
	}
	return 0
}

// Remove drops state for a deleted device.
func (t *Tracker) Remove(id int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.states, id)
}

// Prune removes state for devices that no longer exist. keep is the set of
// currently persisted device IDs.
func (t *Tracker) Prune(keep map[int64]bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id := range t.states {
		if !keep[id] {
			delete(t.states, id)
		}
	}
}
