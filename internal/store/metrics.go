package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// --- health targets & samples ---

// HealthTarget is a monitored network-health target joined with the device's
// current metadata.
type HealthTarget struct {
	DeviceID   int64  `json:"device_id"`
	IP         string `json:"ip"`
	Enabled    bool   `json:"enabled"`
	CreatedAt  int64  `json:"created_at"`
	DeviceIP   string `json:"device_ip"`
	Name       string `json:"name"`
	Hostname   string `json:"hostname"`
	Type       string `json:"type"`
	IsGateway  bool   `json:"is_gateway"`
	Network    string `json:"network"`
	Online     bool   `json:"online"`
	LastSeenAt int64  `json:"last_seen"`
}

// ListHealthTargets returns all health targets (gateway first, then by device
// id), joined with the devices table. Targets whose device no longer exists
// are omitted (the FK cascade normally deletes them).
func (s *Store) ListHealthTargets(ctx context.Context) ([]HealthTarget, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT t.device_id, t.ip, t.enabled, t.created_at,
		       d.ip, d.name, d.hostname, d.type, d.is_gateway, d.network, d.online, d.last_seen
		FROM health_targets t JOIN devices d ON d.id = t.device_id
		ORDER BY d.is_gateway DESC, t.device_id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list health targets: %w", err)
	}
	defer rows.Close()
	out := []HealthTarget{}
	for rows.Next() {
		var t HealthTarget
		var enabled, gw, online int
		if err := rows.Scan(&t.DeviceID, &t.IP, &enabled, &t.CreatedAt,
			&t.DeviceIP, &t.Name, &t.Hostname, &t.Type, &gw, &t.Network, &online, &t.LastSeenAt); err != nil {
			return nil, fmt.Errorf("store: scan health target: %w", err)
		}
		t.Enabled = enabled != 0
		t.IsGateway = gw != 0
		t.Online = online != 0
		out = append(out, t)
	}
	return out, rows.Err()
}

// CountHealthTargets reports how many target rows exist (including rows whose
// device vanished before the cascade could run).
func (s *Store) CountHealthTargets(ctx context.Context) (int, error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM health_targets`).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count health targets: %w", err)
	}
	return n, nil
}

// ReplaceHealthTargets atomically replaces health_targets with rows for
// deviceIDs (ip is resolved from the devices table; rows for missing devices
// are skipped). Existing rows for the same device keep their created_at and
// enabled=1. Returns the number of rows written.
func (s *Store) ReplaceHealthTargets(ctx context.Context, deviceIDs []int64, now int64) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("store: replace health targets: %w", err)
	}
	defer tx.Rollback()
	existing := map[int64]bool{}
	rows, err := tx.QueryContext(ctx, `SELECT device_id, ip, enabled FROM health_targets`)
	if err != nil {
		return 0, fmt.Errorf("store: replace health targets: read existing: %w", err)
	}
	existingIP := map[int64]string{}
	for rows.Next() {
		var id int64
		var ip string
		var en int
		if err := rows.Scan(&id, &ip, &en); err != nil {
			rows.Close()
			return 0, err
		}
		existing[id] = true
		existingIP[id] = ip
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	want := map[int64]bool{}
	for _, id := range deviceIDs {
		want[id] = true
	}
	// Delete rows no longer in the set.
	for id := range existing {
		if !want[id] {
			if _, err := tx.ExecContext(ctx, `DELETE FROM health_targets WHERE device_id = ?`, id); err != nil {
				return 0, fmt.Errorf("store: delete health target %d: %w", id, err)
			}
		}
	}
	// Upsert the desired set.
	written := 0
	for _, id := range deviceIDs {
		var ip string
		err := tx.QueryRowContext(ctx, `SELECT ip FROM devices WHERE id = ?`, id).Scan(&ip)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, fmt.Errorf("store: replace health targets: device %d: %w", id, err)
		}
		if existing[id] {
			if _, err := tx.ExecContext(ctx, `UPDATE health_targets SET ip = ?, enabled = 1 WHERE device_id = ?`, ip, id); err != nil {
				return 0, fmt.Errorf("store: update health target %d: %w", id, err)
			}
		} else {
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO health_targets (device_id, ip, enabled, created_at) VALUES (?, ?, 1, ?)`, id, ip, now); err != nil {
				return 0, fmt.Errorf("store: insert health target %d: %w", id, err)
			}
		}
		written++
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("store: commit health targets: %w", err)
	}
	return written, nil
}

// SyncHealthTargetIPs updates health_targets.ip from the devices table when a
// device's IP changed, and removes targets whose device no longer exists.
// Returns the number of rows whose IP changed.
func (s *Store) SyncHealthTargetIPs(ctx context.Context) (int, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE health_targets SET ip = COALESCE((SELECT ip FROM devices WHERE devices.id = health_targets.device_id), ip)
		WHERE EXISTS (SELECT 1 FROM devices WHERE devices.id = health_targets.device_id
		              AND devices.ip <> '' AND devices.ip <> health_targets.ip)`)
	if err != nil {
		return 0, fmt.Errorf("store: sync health target ips: %w", err)
	}
	n, _ := res.RowsAffected()
	if _, err := s.db.ExecContext(ctx, `DELETE FROM health_targets WHERE device_id NOT IN (SELECT id FROM devices)`); err != nil {
		return int(n), fmt.Errorf("store: prune health targets: %w", err)
	}
	return int(n), nil
}

// HealthSample is one network-health measurement for a target.
type HealthSample struct {
	ID       int64    `json:"-"`
	TargetIP string   `json:"target_ip"`
	DeviceID *int64   `json:"device_id,omitempty"`
	TS       int64    `json:"ts"`
	Sent     int      `json:"sent"`
	Lost     int      `json:"lost"`
	RTTMinMS *float64 `json:"rtt_min_ms"`
	RTTAvgMS *float64 `json:"rtt_avg_ms"`
	RTTMaxMS *float64 `json:"rtt_max_ms"`
	JitterMS *float64 `json:"jitter_ms"`
	Source   string   `json:"source"`
	LossPct  float64  `json:"loss_pct"`
	RTTValid bool     `json:"-"`
}

// LossPercent returns the packet loss percentage for the sample.
func (h HealthSample) LossPercent() float64 {
	if h.Sent <= 0 {
		return 0
	}
	return float64(h.Lost) / float64(h.Sent) * 100
}

// InsertHealthSample appends one sample.
func (s *Store) InsertHealthSample(ctx context.Context, h HealthSample) error {
	var devID any
	if h.DeviceID != nil {
		devID = *h.DeviceID
	}
	var minV, avgV, maxV, jitV any
	if h.RTTMinMS != nil {
		minV = *h.RTTMinMS
	}
	if h.RTTAvgMS != nil {
		avgV = *h.RTTAvgMS
	}
	if h.RTTMaxMS != nil {
		maxV = *h.RTTMaxMS
	}
	if h.JitterMS != nil {
		jitV = *h.JitterMS
	}
	src := h.Source
	if src == "" {
		src = "icmp"
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO health_samples (target_ip, device_id, ts, sent, lost, rtt_min_ms, rtt_avg_ms, rtt_max_ms, jitter_ms, source)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		h.TargetIP, devID, h.TS, h.Sent, h.Lost, minV, avgV, maxV, jitV, src)
	if err != nil {
		return fmt.Errorf("store: insert health sample: %w", err)
	}
	return nil
}

func scanHealthSample(r rowScanner) (HealthSample, error) {
	var h HealthSample
	var devID sql.NullInt64
	var minV, avgV, maxV, jitV sql.NullFloat64
	if err := r.Scan(&h.ID, &h.TargetIP, &devID, &h.TS, &h.Sent, &h.Lost,
		&minV, &avgV, &maxV, &jitV, &h.Source); err != nil {
		return HealthSample{}, err
	}
	if devID.Valid {
		id := devID.Int64
		h.DeviceID = &id
	}
	if minV.Valid {
		v := minV.Float64
		h.RTTMinMS = &v
	}
	if avgV.Valid {
		v := avgV.Float64
		h.RTTAvgMS = &v
	}
	if maxV.Valid {
		v := maxV.Float64
		h.RTTMaxMS = &v
	}
	if jitV.Valid {
		v := jitV.Float64
		h.JitterMS = &v
	}
	h.LossPct = h.LossPercent()
	return h, nil
}

const healthSampleColumns = `id, target_ip, device_id, ts, sent, lost, rtt_min_ms, rtt_avg_ms, rtt_max_ms, jitter_ms, source`

// ListHealthSamples returns samples for targetIP in [from, to] ascending by ts.
func (s *Store) ListHealthSamples(ctx context.Context, targetIP string, from, to int64) ([]HealthSample, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+healthSampleColumns+` FROM health_samples
		 WHERE target_ip = ? AND ts >= ? AND ts <= ? ORDER BY ts ASC, id ASC`, targetIP, from, to)
	if err != nil {
		return nil, fmt.Errorf("store: list health samples: %w", err)
	}
	return scanHealthSamples(rows)
}

// ListHealthSamplesByDevice returns samples for a device id in [from, to]
// ascending by ts.
func (s *Store) ListHealthSamplesByDevice(ctx context.Context, deviceID int64, from, to int64) ([]HealthSample, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+healthSampleColumns+` FROM health_samples
		 WHERE device_id = ? AND ts >= ? AND ts <= ? ORDER BY ts ASC, id ASC`, deviceID, from, to)
	if err != nil {
		return nil, fmt.Errorf("store: list health samples by device: %w", err)
	}
	return scanHealthSamples(rows)
}

// LatestHealthSample returns the newest sample for targetIP (ok=false when
// there is none).
func (s *Store) LatestHealthSample(ctx context.Context, targetIP string) (HealthSample, bool, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+healthSampleColumns+` FROM health_samples WHERE target_ip = ? ORDER BY ts DESC, id DESC LIMIT 1`, targetIP)
	h, err := scanHealthSample(row)
	if errors.Is(err, sql.ErrNoRows) {
		return HealthSample{}, false, nil
	}
	if err != nil {
		return HealthSample{}, false, fmt.Errorf("store: latest health sample: %w", err)
	}
	return h, true, nil
}

// LatestHealthSampleAtOrBefore returns the newest sample at or before ts.
func (s *Store) LatestHealthSampleAtOrBefore(ctx context.Context, targetIP string, ts int64) (HealthSample, bool, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+healthSampleColumns+` FROM health_samples WHERE target_ip = ? AND ts <= ? ORDER BY ts DESC, id DESC LIMIT 1`, targetIP, ts)
	h, err := scanHealthSample(row)
	if errors.Is(err, sql.ErrNoRows) {
		return HealthSample{}, false, nil
	}
	if err != nil {
		return HealthSample{}, false, fmt.Errorf("store: latest health sample: %w", err)
	}
	return h, true, nil
}

func scanHealthSamples(rows *sql.Rows) ([]HealthSample, error) {
	defer rows.Close()
	out := []HealthSample{}
	for rows.Next() {
		h, err := scanHealthSample(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan health sample: %w", err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate health samples: %w", err)
	}
	return out, nil
}

// PurgeHealthSamplesBefore deletes samples older than ts.
func (s *Store) PurgeHealthSamplesBefore(ctx context.Context, ts int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM health_samples WHERE ts < ?`, ts)
	if err != nil {
		return 0, fmt.Errorf("store: purge health samples: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// --- DNS samples ---

// DNSSample is one domain resolution measurement.
type DNSSample struct {
	ID         int64    `json:"-"`
	TS         int64    `json:"ts"`
	Domain     string   `json:"domain"`
	Resolver   string   `json:"resolver"`
	OK         bool     `json:"ok"`
	DurationMS float64  `json:"duration_ms"`
	IPs        []string `json:"ips"`
	Error      string   `json:"error"`
}

// InsertDNSSample appends one DNS sample.
func (s *Store) InsertDNSSample(ctx context.Context, d DNSSample) error {
	ips, err := json.Marshal(nonNil(d.IPs))
	if err != nil {
		return fmt.Errorf("store: marshal dns ips: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO dns_samples (ts, domain, resolver, ok, duration_ms, ips, error)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		d.TS, d.Domain, d.Resolver, boolInt(d.OK), d.DurationMS, string(ips), d.Error)
	if err != nil {
		return fmt.Errorf("store: insert dns sample: %w", err)
	}
	return nil
}

// ListDNSSamples returns samples in [from, to] ordered by domain, ts.
func (s *Store) ListDNSSamples(ctx context.Context, from, to int64) ([]DNSSample, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ts, domain, resolver, ok, duration_ms, ips, error FROM dns_samples
		 WHERE ts >= ? AND ts <= ? ORDER BY domain ASC, ts ASC, id ASC`, from, to)
	if err != nil {
		return nil, fmt.Errorf("store: list dns samples: %w", err)
	}
	defer rows.Close()
	out := []DNSSample{}
	for rows.Next() {
		var d DNSSample
		var ok int
		var ips string
		if err := rows.Scan(&d.TS, &d.Domain, &d.Resolver, &ok, &d.DurationMS, &ips, &d.Error); err != nil {
			return nil, fmt.Errorf("store: scan dns sample: %w", err)
		}
		d.OK = ok != 0
		if ips != "" {
			_ = json.Unmarshal([]byte(ips), &d.IPs)
		}
		d.IPs = nonNil(d.IPs)
		out = append(out, d)
	}
	return out, rows.Err()
}

// LatestDNSSample returns the newest DNS sample (ok=false when empty).
func (s *Store) LatestDNSSample(ctx context.Context) (DNSSample, bool, error) {
	var d DNSSample
	var ok int
	var ips string
	err := s.db.QueryRowContext(ctx,
		`SELECT ts, domain, resolver, ok, duration_ms, ips, error FROM dns_samples ORDER BY ts DESC, id DESC LIMIT 1`).
		Scan(&d.TS, &d.Domain, &d.Resolver, &ok, &d.DurationMS, &ips, &d.Error)
	if errors.Is(err, sql.ErrNoRows) {
		return DNSSample{}, false, nil
	}
	if err != nil {
		return DNSSample{}, false, fmt.Errorf("store: latest dns sample: %w", err)
	}
	d.OK = ok != 0
	if ips != "" {
		_ = json.Unmarshal([]byte(ips), &d.IPs)
	}
	d.IPs = nonNil(d.IPs)
	return d, true, nil
}

// PurgeDNSSamplesBefore deletes samples older than ts.
func (s *Store) PurgeDNSSamplesBefore(ctx context.Context, ts int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM dns_samples WHERE ts < ?`, ts)
	if err != nil {
		return 0, fmt.Errorf("store: purge dns samples: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// --- speed samples ---

// SpeedSample is one speed test result (download + optional upload).
type SpeedSample struct {
	ID           int64   `json:"-"`
	TS           int64   `json:"ts"`
	URL          string  `json:"-"`
	Bytes        int64   `json:"bytes"`
	DurationMS   float64 `json:"duration_ms"`
	TTFBMS       float64 `json:"ttfb_ms"`
	Mbps         float64 `json:"mbps"`
	OK           bool    `json:"ok"`
	Error        string  `json:"error"`
	UpBytes      int64   `json:"up_bytes"`
	UpDurationMS float64 `json:"up_duration_ms"`
	UpTTFBMS     float64 `json:"up_ttfb_ms"`
	UpMbps       float64 `json:"up_mbps"`
	UpOK         bool    `json:"up_ok"`
	UpError      string  `json:"up_error"`
}

// UploadTested reports whether the sample carries an upload measurement
// (successful or failed). Rows written before migration 0014, or runs with
// the upload test skipped/disabled, have all-zero defaults and report false.
func (sp SpeedSample) UploadTested() bool {
	return sp.UpOK || sp.UpError != "" || sp.UpBytes > 0 || sp.UpDurationMS > 0 || sp.UpTTFBMS > 0
}

// InsertSpeedSample appends one speed test result.
func (s *Store) InsertSpeedSample(ctx context.Context, sp SpeedSample) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO speed_samples (ts, url, bytes, duration_ms, ttfb_ms, mbps, ok, error,
			up_bytes, up_duration_ms, up_ttfb_ms, up_mbps, up_ok, up_error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sp.TS, sp.URL, sp.Bytes, sp.DurationMS, sp.TTFBMS, sp.Mbps, boolInt(sp.OK), sp.Error,
		sp.UpBytes, sp.UpDurationMS, sp.UpTTFBMS, sp.UpMbps, boolInt(sp.UpOK), sp.UpError)
	if err != nil {
		return fmt.Errorf("store: insert speed sample: %w", err)
	}
	return nil
}

func scanSpeedSample(r rowScanner, withURL bool) (SpeedSample, error) {
	var sp SpeedSample
	var ok, upOK int
	var err error
	if withURL {
		err = r.Scan(&sp.TS, &sp.URL, &sp.Bytes, &sp.DurationMS, &sp.TTFBMS, &sp.Mbps, &ok, &sp.Error,
			&sp.UpBytes, &sp.UpDurationMS, &sp.UpTTFBMS, &sp.UpMbps, &upOK, &sp.UpError)
	} else {
		err = r.Scan(&sp.TS, &sp.Bytes, &sp.DurationMS, &sp.TTFBMS, &sp.Mbps, &ok, &sp.Error,
			&sp.UpBytes, &sp.UpDurationMS, &sp.UpTTFBMS, &sp.UpMbps, &upOK, &sp.UpError)
	}
	if err != nil {
		return SpeedSample{}, err
	}
	sp.OK = ok != 0
	sp.UpOK = upOK != 0
	return sp, nil
}

// ListSpeedSamples returns samples in [from, to] ascending by ts.
func (s *Store) ListSpeedSamples(ctx context.Context, from, to int64) ([]SpeedSample, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ts, bytes, duration_ms, ttfb_ms, mbps, ok, error,
			up_bytes, up_duration_ms, up_ttfb_ms, up_mbps, up_ok, up_error
		 FROM speed_samples
		 WHERE ts >= ? AND ts <= ? ORDER BY ts ASC, id ASC`, from, to)
	if err != nil {
		return nil, fmt.Errorf("store: list speed samples: %w", err)
	}
	defer rows.Close()
	out := []SpeedSample{}
	for rows.Next() {
		sp, err := scanSpeedSample(rows, false)
		if err != nil {
			return nil, fmt.Errorf("store: scan speed sample: %w", err)
		}
		out = append(out, sp)
	}
	return out, rows.Err()
}

// LatestSpeedSample returns the newest speed sample (ok=false when empty).
func (s *Store) LatestSpeedSample(ctx context.Context) (SpeedSample, bool, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT ts, url, bytes, duration_ms, ttfb_ms, mbps, ok, error,
			up_bytes, up_duration_ms, up_ttfb_ms, up_mbps, up_ok, up_error
		 FROM speed_samples ORDER BY ts DESC, id DESC LIMIT 1`)
	sp, err := scanSpeedSample(row, true)
	if errors.Is(err, sql.ErrNoRows) {
		return SpeedSample{}, false, nil
	}
	if err != nil {
		return SpeedSample{}, false, fmt.Errorf("store: latest speed sample: %w", err)
	}
	return sp, true, nil
}

// PurgeSpeedSamplesBefore deletes samples older than ts.
func (s *Store) PurgeSpeedSamplesBefore(ctx context.Context, ts int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM speed_samples WHERE ts < ?`, ts)
	if err != nil {
		return 0, fmt.Errorf("store: purge speed samples: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// --- IPv6 snapshots ---

// InsertIPv6Snapshot stores one snapshot JSON document.
func (s *Store) InsertIPv6Snapshot(ctx context.Context, ts int64, doc string) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO ipv6_snapshots (ts, json) VALUES (?, ?)`, ts, doc)
	if err != nil {
		return fmt.Errorf("store: insert ipv6 snapshot: %w", err)
	}
	return nil
}

// LatestIPv6Snapshot returns the newest snapshot (ok=false when empty).
func (s *Store) LatestIPv6Snapshot(ctx context.Context) (ts int64, doc string, ok bool, err error) {
	err = s.db.QueryRowContext(ctx,
		`SELECT ts, json FROM ipv6_snapshots ORDER BY ts DESC, id DESC LIMIT 1`).Scan(&ts, &doc)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, fmt.Errorf("store: latest ipv6 snapshot: %w", err)
	}
	return ts, doc, true, nil
}

// PurgeIPv6SnapshotsBefore deletes snapshots older than ts while always
// keeping the newest snapshot.
func (s *Store) PurgeIPv6SnapshotsBefore(ctx context.Context, ts int64) (int64, error) {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM ipv6_snapshots WHERE ts < ? AND id <> (SELECT id FROM ipv6_snapshots ORDER BY ts DESC, id DESC LIMIT 1)`, ts)
	if err != nil {
		return 0, fmt.Errorf("store: purge ipv6 snapshots: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// NotificationKindValid reports whether kind is a recognized notification kind.
// The notifications.kind column is free-form TEXT; this documents the known
// set (including "health" added in Phase 2).
func NotificationKindValid(kind string) bool {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "info", "new_device", "public_ip", "upnp", "system", "health", "security":
		return true
	}
	return false
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
