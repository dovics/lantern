package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PortMapping is the legacy local-only port_mappings table row (skeleton
// compatibility; the real UPnP ledger lives in upnp_owned_mappings and
// internal/upnp).
type PortMapping struct {
	ID            int64  `json:"id"`
	DeviceID      *int64 `json:"device_id,omitempty"`
	Name          string `json:"name"`
	Protocol      string `json:"protocol"`
	ExternalPort  int    `json:"external_port"`
	InternalPort  int    `json:"internal_port"`
	InternalIP    string `json:"internal_ip"`
	Enabled       bool   `json:"enabled"`
	LeaseDuration int    `json:"lease_duration"`
	Source        string `json:"source"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
}

// ListPortMappings returns all stored legacy port mappings ordered by external port.
func (s *Store) ListPortMappings(ctx context.Context) ([]PortMapping, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, device_id, name, protocol, external_port, internal_port, internal_ip,
		       enabled, lease_duration, source, created_at, updated_at
		FROM port_mappings ORDER BY protocol, external_port`)
	if err != nil {
		return nil, fmt.Errorf("store: list port mappings: %w", err)
	}
	defer rows.Close()
	out := []PortMapping{}
	for rows.Next() {
		m, err := scanPortMapping(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan port mapping: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate port mappings: %w", err)
	}
	return out, nil
}

// UpsertPortMapping inserts or replaces a legacy mapping keyed by (protocol, external_port).
func (s *Store) UpsertPortMapping(ctx context.Context, m PortMapping) (PortMapping, error) {
	now := time.Now().Unix()
	if m.Protocol == "" {
		m.Protocol = "TCP"
	}
	if m.Source == "" {
		m.Source = "manual"
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO port_mappings (device_id, name, protocol, external_port, internal_port, internal_ip, enabled, lease_duration, source, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(protocol, external_port) DO UPDATE SET
			device_id      = excluded.device_id,
			name           = excluded.name,
			internal_port  = excluded.internal_port,
			internal_ip    = excluded.internal_ip,
			enabled        = excluded.enabled,
			lease_duration = excluded.lease_duration,
			source         = excluded.source,
			updated_at     = excluded.updated_at
	`, m.DeviceID, m.Name, m.Protocol, m.ExternalPort, m.InternalPort, m.InternalIP,
		m.Enabled, m.LeaseDuration, m.Source, m.CreatedAt, m.UpdatedAt)
	if err != nil {
		return PortMapping{}, fmt.Errorf("store: upsert port mapping: %w", err)
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT id, device_id, name, protocol, external_port, internal_port, internal_ip,
		       enabled, lease_duration, source, created_at, updated_at
		FROM port_mappings WHERE protocol = ? AND external_port = ?`, m.Protocol, m.ExternalPort)
	out, err := scanPortMapping(row)
	if errors.Is(err, sql.ErrNoRows) {
		return PortMapping{}, ErrNotFound
	}
	return out, err
}

// DeletePortMapping removes a legacy mapping by id.
func (s *Store) DeletePortMapping(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM port_mappings WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete port mapping: %w", err)
	}
	return requireAffected(res, "port mapping")
}

func scanPortMapping(r rowScanner) (PortMapping, error) {
	var (
		m        PortMapping
		deviceID sql.NullInt64
		enabled  int
	)
	if err := r.Scan(&m.ID, &deviceID, &m.Name, &m.Protocol, &m.ExternalPort, &m.InternalPort,
		&m.InternalIP, &enabled, &m.LeaseDuration, &m.Source, &m.CreatedAt, &m.UpdatedAt); err != nil {
		return PortMapping{}, err
	}
	if deviceID.Valid {
		m.DeviceID = &deviceID.Int64
	}
	m.Enabled = enabled != 0
	return m, nil
}
