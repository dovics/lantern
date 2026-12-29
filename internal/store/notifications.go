package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// DeviceEvent is a row of the per-device history table.
type DeviceEvent struct {
	ID         int64  `json:"id"`
	DeviceID   int64  `json:"device_id"`
	Kind       string `json:"kind"` // online|offline|seen|ip_change|note
	Detail     string `json:"detail"`
	Meta       string `json:"meta,omitempty"` // optional JSON object with structured detail
	OccurredAt int64  `json:"occurred_at"`
}

// AddDeviceEvent appends a history event for a device using the current time.
func (s *Store) AddDeviceEvent(ctx context.Context, deviceID int64, kind, detail string) (DeviceEvent, error) {
	return s.AddDeviceEventAt(ctx, deviceID, kind, detail, "", time.Now().Unix())
}

// AddDeviceEventMeta appends a history event with a structured JSON meta blob
// (for example {"ip":"192.168.1.34","old_ip":"192.168.1.35"}). metaJSON must be
// valid JSON or empty.
func (s *Store) AddDeviceEventMeta(ctx context.Context, deviceID int64, kind, detail, metaJSON string, at int64) (DeviceEvent, error) {
	return s.AddDeviceEventAt(ctx, deviceID, kind, detail, metaJSON, at)
}

// AddDeviceEventAt appends a history event with an explicit timestamp.
func (s *Store) AddDeviceEventAt(ctx context.Context, deviceID int64, kind, detail, metaJSON string, at int64) (DeviceEvent, error) {
	if at == 0 {
		at = time.Now().Unix()
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO device_events (device_id, kind, detail, meta, occurred_at) VALUES (?, ?, ?, ?, ?)`,
		deviceID, kind, detail, metaJSON, at)
	if err != nil {
		return DeviceEvent{}, fmt.Errorf("store: add device event: %w", err)
	}
	id, _ := res.LastInsertId()
	return DeviceEvent{ID: id, DeviceID: deviceID, Kind: kind, Detail: detail, Meta: metaJSON, OccurredAt: at}, nil
}

// OfflineSinceByDevice returns, for every device that has an "offline" event,
// the unix time of its most recent offline transition (device_id -> occurred_at).
// It powers adaptive short-interval probing of recently offline devices.
func (s *Store) OfflineSinceByDevice(ctx context.Context) (map[int64]int64, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT device_id, MAX(occurred_at) FROM device_events WHERE kind = 'offline' GROUP BY device_id`)
	if err != nil {
		return nil, fmt.Errorf("store: offline since by device: %w", err)
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var id, at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, fmt.Errorf("store: scan offline since: %w", err)
		}
		out[id] = at
	}
	return out, rows.Err()
}

// ListDeviceEvents returns the most recent events for a device (newest first).
func (s *Store) ListDeviceEvents(ctx context.Context, deviceID int64, limit int) ([]DeviceEvent, error) {
	return s.ListDeviceEventsPage(ctx, deviceID, limit, 0, 0)
}

// ListDeviceEventsPage returns events for a device newest first. limit <= 0
// or > 500 defaults to 100. before (>0) returns events with id < before (for
// cursor pagination) and offset (>0) skips that many rows (for offset
// pagination). The two can be combined but typically one is used.
func (s *Store) ListDeviceEventsPage(ctx context.Context, deviceID int64, limit int, before, offset int64) ([]DeviceEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, device_id, kind, detail, meta, occurred_at FROM device_events
		 WHERE device_id = ? AND (? = 0 OR id < ?)
		 ORDER BY id DESC LIMIT ? OFFSET ?`,
		deviceID, before, before, limit, offset)
	if err != nil {
		return nil, fmt.Errorf("store: list device events: %w", err)
	}
	defer rows.Close()
	out := []DeviceEvent{}
	for rows.Next() {
		var e DeviceEvent
		if err := rows.Scan(&e.ID, &e.DeviceID, &e.Kind, &e.Detail, &e.Meta, &e.OccurredAt); err != nil {
			return nil, fmt.Errorf("store: scan device event: %w", err)
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate device events: %w", err)
	}
	return out, nil
}

// CountDeviceEvents returns the number of history events for a device.
func (s *Store) CountDeviceEvents(ctx context.Context, deviceID int64) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM device_events WHERE device_id = ?`, deviceID).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count device events: %w", err)
	}
	return n, nil
}

// --- notifications ---

// Notification is an in-app notification center item.
type Notification struct {
	ID        int64  `json:"id"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	DeviceID  *int64 `json:"device_id,omitempty"`
	ReadAt    *int64 `json:"read_at,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

// CreateNotification inserts a notification and returns it with its ID.
func (s *Store) CreateNotification(ctx context.Context, n Notification) (Notification, error) {
	if n.Kind == "" {
		n.Kind = "info"
	}
	if n.CreatedAt == 0 {
		n.CreatedAt = time.Now().Unix()
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO notifications (kind, title, body, device_id, created_at) VALUES (?, ?, ?, ?, ?)`,
		n.Kind, n.Title, n.Body, n.DeviceID, n.CreatedAt)
	if err != nil {
		return Notification{}, fmt.Errorf("store: create notification: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Notification{}, err
	}
	n.ID = id
	return n, nil
}

// ListNotifications returns notifications newest first along with the total
// unread count.
func (s *Store) ListNotifications(ctx context.Context, limit int) ([]Notification, int, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, kind, title, body, device_id, read_at, created_at FROM notifications ORDER BY created_at DESC, id DESC LIMIT ?`,
		limit)
	if err != nil {
		return nil, 0, fmt.Errorf("store: list notifications: %w", err)
	}
	defer rows.Close()
	out := []Notification{}
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return nil, 0, fmt.Errorf("store: scan notification: %w", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store: iterate notifications: %w", err)
	}
	var unread int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notifications WHERE read_at IS NULL`).Scan(&unread); err != nil {
		return nil, 0, fmt.Errorf("store: count unread: %w", err)
	}
	return out, unread, nil
}

// MarkNotificationRead sets read_at on one notification (idempotent).
func (s *Store) MarkNotificationRead(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE notifications SET read_at = COALESCE(read_at, ?) WHERE id = ?`, time.Now().Unix(), id)
	if err != nil {
		return fmt.Errorf("store: mark notification read: %w", err)
	}
	return requireAffected(res, "notification")
}

// MarkAllNotificationsRead marks every unread notification as read.
func (s *Store) MarkAllNotificationsRead(ctx context.Context) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`UPDATE notifications SET read_at = ? WHERE read_at IS NULL`, time.Now().Unix())
	if err != nil {
		return 0, fmt.Errorf("store: mark all notifications read: %w", err)
	}
	return res.RowsAffected()
}

func scanNotification(r rowScanner) (Notification, error) {
	var (
		n        Notification
		deviceID sql.NullInt64
		readAt   sql.NullInt64
	)
	if err := r.Scan(&n.ID, &n.Kind, &n.Title, &n.Body, &deviceID, &readAt, &n.CreatedAt); err != nil {
		return Notification{}, err
	}
	if deviceID.Valid {
		n.DeviceID = &deviceID.Int64
	}
	if readAt.Valid {
		n.ReadAt = &readAt.Int64
	}
	return n, nil
}

var _ = errors.Is
