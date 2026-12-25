package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Webhook is a persistent outbound webhook subscription. Secret is stored in
// the database but never serialized to the API (callers expose has_secret
// instead).
type Webhook struct {
	ID             int64    `json:"id"`
	Name           string   `json:"name"`
	URL            string   `json:"url"`
	Secret         string   `json:"-"`
	Events         []string `json:"events"`
	Enabled        bool     `json:"enabled"`
	CreatedAt      int64    `json:"created_at"`
	UpdatedAt      int64    `json:"updated_at"`
	LastStatus     int      `json:"last_status"`
	LastError      string   `json:"last_error"`
	LastDeliveryAt int64    `json:"last_delivery_at"`
	FailCount      int      `json:"fail_count"`
	NextRetryAt    int64    `json:"next_retry_at"`
}

const webhookColumns = `id, name, url, secret, events, enabled, created_at, updated_at,
	last_status, last_error, last_delivery_at, fail_count, next_retry_at`

func scanWebhook(r rowScanner) (Webhook, error) {
	var (
		w         Webhook
		eventsRaw string
		enabled   int
	)
	if err := r.Scan(&w.ID, &w.Name, &w.URL, &w.Secret, &eventsRaw, &enabled,
		&w.CreatedAt, &w.UpdatedAt, &w.LastStatus, &w.LastError, &w.LastDeliveryAt,
		&w.FailCount, &w.NextRetryAt); err != nil {
		return Webhook{}, err
	}
	w.Enabled = enabled != 0
	w.Events = decodeStringList(eventsRaw)
	return w, nil
}

func decodeStringList(raw string) []string {
	out := []string{}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return out
	}
	// Minimal JSON string array decoding without importing encoding/json in
	// every caller: delegate to jsonUnmarshalList.
	if err := json.Unmarshal([]byte(raw), &out); err != nil || out == nil {
		return []string{}
	}
	return out
}

func encodeStringList(list []string) string {
	if list == nil {
		list = []string{}
	}
	b, err := json.Marshal(list)
	if err != nil {
		return "[]"
	}
	return string(b)
}

// ListWebhooks returns every webhook ordered by id.
func (s *Store) ListWebhooks(ctx context.Context) ([]Webhook, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+webhookColumns+` FROM webhooks ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("store: list webhooks: %w", err)
	}
	defer rows.Close()
	out := []Webhook{}
	for rows.Next() {
		w, err := scanWebhook(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan webhook: %w", err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate webhooks: %w", err)
	}
	return out, nil
}

// CountWebhooks returns the number of configured webhooks.
func (s *Store) CountWebhooks(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM webhooks`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count webhooks: %w", err)
	}
	return n, nil
}

// GetWebhook loads one webhook by id.
func (s *Store) GetWebhook(ctx context.Context, id int64) (Webhook, error) {
	row := s.db.QueryRowContext(ctx, `SELECT `+webhookColumns+` FROM webhooks WHERE id = ?`, id)
	w, err := scanWebhook(row)
	if errors.Is(err, sql.ErrNoRows) {
		return Webhook{}, ErrNotFound
	}
	if err != nil {
		return Webhook{}, fmt.Errorf("store: get webhook: %w", err)
	}
	return w, nil
}

// CreateWebhook inserts a webhook and returns it with its ID.
func (s *Store) CreateWebhook(ctx context.Context, w Webhook) (Webhook, error) {
	now := w.CreatedAt
	if now == 0 {
		now = time.Now().Unix()
	}
	w.CreatedAt, w.UpdatedAt = now, now
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO webhooks (name, url, secret, events, enabled, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		w.Name, w.URL, w.Secret, encodeStringList(w.Events), boolInt(w.Enabled), w.CreatedAt, w.UpdatedAt)
	if err != nil {
		return Webhook{}, fmt.Errorf("store: create webhook: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return Webhook{}, err
	}
	w.ID = id
	return w, nil
}

// UpdateWebhook writes every mutable field of an existing webhook.
func (s *Store) UpdateWebhook(ctx context.Context, w Webhook) (Webhook, error) {
	w.UpdatedAt = time.Now().Unix()
	res, err := s.db.ExecContext(ctx,
		`UPDATE webhooks SET name = ?, url = ?, secret = ?, events = ?, enabled = ?, updated_at = ? WHERE id = ?`,
		w.Name, w.URL, w.Secret, encodeStringList(w.Events), boolInt(w.Enabled), w.UpdatedAt, w.ID)
	if err != nil {
		return Webhook{}, fmt.Errorf("store: update webhook: %w", err)
	}
	if err := requireAffected(res, "webhook"); err != nil {
		return Webhook{}, err
	}
	return s.GetWebhook(ctx, w.ID)
}

// DeleteWebhook removes a webhook (deliveries cascade).
func (s *Store) DeleteWebhook(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete webhook: %w", err)
	}
	return requireAffected(res, "webhook")
}

// WebhookDelivery is one delivery attempt row.
type WebhookDelivery struct {
	ID         int64   `json:"id"`
	WebhookID  int64   `json:"webhook_id"`
	DeliveryID string  `json:"delivery_id"`
	Event      string  `json:"event"`
	Attempt    int     `json:"attempt"`
	Status     int     `json:"status"`
	OK         bool    `json:"ok"`
	DurationMS float64 `json:"duration_ms"`
	Error      string  `json:"error"`
	CreatedAt  int64   `json:"created_at"`
}

// InsertWebhookDelivery records one delivery attempt.
func (s *Store) InsertWebhookDelivery(ctx context.Context, d WebhookDelivery) error {
	if d.CreatedAt == 0 {
		d.CreatedAt = time.Now().Unix()
	}
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO webhook_deliveries (webhook_id, delivery_id, event, attempt, status, ok, duration_ms, error, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		d.WebhookID, d.DeliveryID, d.Event, d.Attempt, d.Status, boolInt(d.OK), d.DurationMS, d.Error, d.CreatedAt)
	if err != nil {
		return fmt.Errorf("store: insert webhook delivery: %w", err)
	}
	return nil
}

// ListWebhookDeliveries returns the most recent delivery attempts for a
// webhook, newest first.
func (s *Store) ListWebhookDeliveries(ctx context.Context, webhookID int64, limit int) ([]WebhookDelivery, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, webhook_id, delivery_id, event, attempt, status, ok, duration_ms, error, created_at
		 FROM webhook_deliveries WHERE webhook_id = ? ORDER BY id DESC LIMIT ?`, webhookID, limit)
	if err != nil {
		return nil, fmt.Errorf("store: list webhook deliveries: %w", err)
	}
	defer rows.Close()
	out := []WebhookDelivery{}
	for rows.Next() {
		var (
			d  WebhookDelivery
			ok int
		)
		if err := rows.Scan(&d.ID, &d.WebhookID, &d.DeliveryID, &d.Event, &d.Attempt, &d.Status, &ok,
			&d.DurationMS, &d.Error, &d.CreatedAt); err != nil {
			return nil, fmt.Errorf("store: scan webhook delivery: %w", err)
		}
		d.OK = ok != 0
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate webhook deliveries: %w", err)
	}
	return out, nil
}

// RecordWebhookResult updates the delivery status columns on a webhook.
func (s *Store) RecordWebhookResult(ctx context.Context, id int64, status int, lastError string, at int64, failCount int, nextRetryAt int64) error {
	if at == 0 {
		at = time.Now().Unix()
	}
	_, err := s.db.ExecContext(ctx,
		`UPDATE webhooks SET last_status = ?, last_error = ?, last_delivery_at = ?, fail_count = ?, next_retry_at = ? WHERE id = ?`,
		status, lastError, at, failCount, nextRetryAt, id)
	if err != nil {
		return fmt.Errorf("store: record webhook result: %w", err)
	}
	return nil
}

// PurgeWebhookDeliveriesBefore deletes delivery rows older than ts.
func (s *Store) PurgeWebhookDeliveriesBefore(ctx context.Context, ts int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM webhook_deliveries WHERE created_at < ?`, ts)
	if err != nil {
		return 0, fmt.Errorf("store: purge webhook deliveries: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// LatestExposureSnapshot / SaveExposureSnapshot store the latest public
// exposure self-check JSON in the settings table (no extra table needed; the
// snapshot is small and only the latest is kept).
const SettingExposureSnapshot = "security.exposure.latest"

// SaveExposureSnapshot persists the latest exposure self-check document.
func (s *Store) SaveExposureSnapshot(ctx context.Context, doc string) error {
	return s.SetSetting(ctx, SettingExposureSnapshot, doc)
}

// LoadExposureSnapshot returns the persisted exposure document ("" if none).
func (s *Store) LoadExposureSnapshot(ctx context.Context) (string, bool, error) {
	v, ok, err := s.GetSetting(ctx, SettingExposureSnapshot)
	if err != nil {
		return "", false, err
	}
	return v, ok && v != "", nil
}
