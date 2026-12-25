package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SecurityEvent is one row of the passive ARP/security observation log.
type SecurityEvent struct {
	ID       int64  `json:"id"`
	TS       int64  `json:"ts"`
	Kind     string `json:"kind"`     // ip_conflict|gateway_mac_changed|rogue_router|arp_anomaly|multi_ip|accepted_gateway
	Severity string `json:"severity"` // info|low|medium|high
	IP       string `json:"ip"`
	MAC      string `json:"mac"`
	Detail   string `json:"detail"`
	Meta     string `json:"meta,omitempty"`
	AckedAt  *int64 `json:"acked_at,omitempty"`
}

// InsertSecurityEvent appends a security event and fills in ID and TS (when 0).
func (s *Store) InsertSecurityEvent(ctx context.Context, ev SecurityEvent) (SecurityEvent, error) {
	if ev.TS == 0 {
		ev.TS = time.Now().Unix()
	}
	if ev.Severity == "" {
		ev.Severity = "info"
	}
	if ev.Meta == "" {
		ev.Meta = "{}"
	}
	res, err := s.db.ExecContext(ctx,
		`INSERT INTO security_events (ts, kind, severity, ip, mac, detail, meta) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		ev.TS, ev.Kind, ev.Severity, ev.IP, ev.MAC, ev.Detail, ev.Meta)
	if err != nil {
		return SecurityEvent{}, fmt.Errorf("store: insert security event: %w", err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		return SecurityEvent{}, err
	}
	ev.ID = id
	return ev, nil
}

// SecurityEventFilter selects security events for ListSecurityEvents.
type SecurityEventFilter struct {
	From     int64 // inclusive; 0 = no lower bound
	To       int64 // exclusive; 0 = no upper bound
	Kind     string
	Severity string
	Limit    int // <=0 or >500 defaults to 100
}

func securityEventWhere(f SecurityEventFilter) (string, []any) {
	var conds []string
	var args []any
	if f.From > 0 {
		conds = append(conds, "ts >= ?")
		args = append(args, f.From)
	}
	if f.To > 0 {
		conds = append(conds, "ts < ?")
		args = append(args, f.To)
	}
	if k := strings.TrimSpace(f.Kind); k != "" {
		conds = append(conds, "kind = ?")
		args = append(args, k)
	}
	if sv := strings.TrimSpace(f.Severity); sv != "" {
		conds = append(conds, "severity = ?")
		args = append(args, sv)
	}
	where := ""
	if len(conds) > 0 {
		where = " WHERE " + strings.Join(conds, " AND ")
	}
	return where, args
}

// ListSecurityEvents returns matching events newest first.
func (s *Store) ListSecurityEvents(ctx context.Context, f SecurityEventFilter) ([]SecurityEvent, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	where, args := securityEventWhere(f)
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, ts, kind, severity, ip, mac, detail, meta, acked_at FROM security_events`+where+
			` ORDER BY ts DESC, id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, fmt.Errorf("store: list security events: %w", err)
	}
	defer rows.Close()
	out := []SecurityEvent{}
	for rows.Next() {
		var (
			e     SecurityEvent
			acked sql.NullInt64
		)
		if err := rows.Scan(&e.ID, &e.TS, &e.Kind, &e.Severity, &e.IP, &e.MAC, &e.Detail, &e.Meta, &acked); err != nil {
			return nil, fmt.Errorf("store: scan security event: %w", err)
		}
		if acked.Valid {
			v := acked.Int64
			e.AckedAt = &v
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate security events: %w", err)
	}
	return out, nil
}

// CountSecurityEvents returns the number of events matching f (Limit ignored).
func (s *Store) CountSecurityEvents(ctx context.Context, f SecurityEventFilter) (int, error) {
	where, args := securityEventWhere(f)
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM security_events`+where, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count security events: %w", err)
	}
	return n, nil
}

// SecurityEventCounts returns counts grouped by kind and severity for events
// matching f (from/to/kind/severity; Limit ignored).
func (s *Store) SecurityEventCounts(ctx context.Context, f SecurityEventFilter) (byKind, bySeverity map[string]int, err error) {
	byKind = map[string]int{}
	bySeverity = map[string]int{}
	where, args := securityEventWhere(f)
	rows, err := s.db.QueryContext(ctx,
		`SELECT kind, severity, COUNT(*) FROM security_events`+where+` GROUP BY kind, severity`, args...)
	if err != nil {
		return nil, nil, fmt.Errorf("store: security event counts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, sev string
		var n int
		if err := rows.Scan(&kind, &sev, &n); err != nil {
			return nil, nil, fmt.Errorf("store: scan security event counts: %w", err)
		}
		byKind[kind] += n
		bySeverity[sev] += n
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("store: iterate security event counts: %w", err)
	}
	return byKind, bySeverity, nil
}

// CountUnackedSecurityEvents counts unacknowledged events with the given
// minimum severity ("" = any) since ts (0 = any time).
func (s *Store) CountUnackedSecurityEvents(ctx context.Context, since int64, severities ...string) (int, error) {
	query := `SELECT COUNT(*) FROM security_events WHERE acked_at IS NULL`
	var args []any
	if since > 0 {
		query += ` AND ts >= ?`
		args = append(args, since)
	}
	if len(severities) > 0 {
		ph := make([]string, len(severities))
		for i, sv := range severities {
			ph[i] = "?"
			args = append(args, sv)
		}
		query += ` AND severity IN (` + strings.Join(ph, ",") + `)`
	}
	var n int
	if err := s.db.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count unacked security events: %w", err)
	}
	return n, nil
}

// AckSecurityEvent marks one security event acknowledged (idempotent).
func (s *Store) AckSecurityEvent(ctx context.Context, id int64, at int64) error {
	if at == 0 {
		at = time.Now().Unix()
	}
	res, err := s.db.ExecContext(ctx, `UPDATE security_events SET acked_at = COALESCE(acked_at, ?) WHERE id = ?`, at, id)
	if err != nil {
		return fmt.Errorf("store: ack security event: %w", err)
	}
	return requireAffected(res, "security event")
}

// AckAllSecurityEvents acknowledges every unacknowledged event and returns the
// number newly acknowledged.
func (s *Store) AckAllSecurityEvents(ctx context.Context, at int64) (int64, error) {
	if at == 0 {
		at = time.Now().Unix()
	}
	res, err := s.db.ExecContext(ctx, `UPDATE security_events SET acked_at = ? WHERE acked_at IS NULL`, at)
	if err != nil {
		return 0, fmt.Errorf("store: ack all security events: %w", err)
	}
	return res.RowsAffected()
}

// PurgeSecurityEventsBefore deletes events older than ts.
func (s *Store) PurgeSecurityEventsBefore(ctx context.Context, ts int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM security_events WHERE ts < ?`, ts)
	if err != nil {
		return 0, fmt.Errorf("store: purge security events: %w", err)
	}
	n, _ := res.RowsAffected()
	return n, nil
}

var _ = errors.Is
