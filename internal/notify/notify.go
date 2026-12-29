// Package notify implements LANtern's in-app notification center: it persists
// notifications to SQLite via the store and fans them out to SSE subscribers
// (the browser notification bell). There is no Slack/email integration by
// design.
package notify

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/dovics/lantern/internal/store"
)

// Event is the JSON payload pushed to SSE subscribers. Type is one of
// "notification", "device", "scan", "service_scan", "public_ip", "upnp",
// "metrics", "security", "layout", "ssh_transfer" or "heartbeat".
type Event struct {
	Type    string `json:"type"`
	Payload any    `json:"payload,omitempty"`
	At      int64  `json:"at"`
}

// Event types broadcast to SSE subscribers.
const (
	EventNotification = "notification"
	EventDevice       = "device"
	EventScan         = "scan"
	// EventServiceScan reports on-demand service rescan progress
	// (POST /api/services/rescan): start, per-device switch, throttled full
	// port scan progress and the final done event with per-device results.
	EventServiceScan = "service_scan"
	EventPublicIP    = "public_ip"
	EventUPnP        = "upnp"
	EventMetrics     = "metrics"
	EventSecurity    = "security"
	EventLayout      = "layout"
	// EventSSHTransfer reports progress and terminal state of a device-to-
	// device SSH transfer (throttled; payload carries transfer_id/status/bytes).
	EventSSHTransfer = "ssh_transfer"
	EventHeartbeat   = "heartbeat"
)

// Center is the notification service. It is safe for concurrent use.
type Center struct {
	store *store.Store

	mu   sync.RWMutex
	subs map[chan Event]struct{}
}

// NewCenter creates a notification center backed by the given store.
func NewCenter(st *store.Store) *Center {
	return &Center{store: st, subs: make(map[chan Event]struct{})}
}

// Notify persists a notification and broadcasts it to all subscribers.
func (c *Center) Notify(ctx context.Context, kind, title, body string, deviceID *int64) (store.Notification, error) {
	n, err := c.store.CreateNotification(ctx, store.Notification{
		Kind: kind, Title: title, Body: body, DeviceID: deviceID,
	})
	if err != nil {
		return store.Notification{}, err
	}
	c.Broadcast(Event{Type: EventNotification, Payload: n, At: time.Now().Unix()})
	return n, nil
}

// Broadcast pushes an event to every current subscriber. Slow subscribers
// drop the event rather than blocking the caller.
func (c *Center) Broadcast(ev Event) {
	if ev.At == 0 {
		ev.At = time.Now().Unix()
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	for ch := range c.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Subscribe registers an SSE listener. The returned cancel function must be
// called (typically deferred) when the stream ends.
func (c *Center) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 32)
	c.mu.Lock()
	c.subs[ch] = struct{}{}
	c.mu.Unlock()
	cancel := func() {
		c.mu.Lock()
		if _, ok := c.subs[ch]; ok {
			delete(c.subs, ch)
			close(ch)
		}
		c.mu.Unlock()
	}
	return ch, cancel
}

// SubscriberCount reports the number of active SSE subscribers.
func (c *Center) SubscriberCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.subs)
}

// String helps debugging.
func (c *Center) String() string {
	return fmt.Sprintf("notify.Center{subscribers=%d}", c.SubscriberCount())
}
