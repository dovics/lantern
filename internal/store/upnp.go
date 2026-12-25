package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// OwnedMapping is a row of the upnp_owned_mappings ledger: a port mapping
// that LANtern created (or adopted) and is responsible for keeping alive.
type OwnedMapping struct {
	ID            int64  `json:"id"`
	Protocol      string `json:"protocol"` // "TCP" | "UDP"
	ExternalPort  int    `json:"external_port"`
	InternalPort  int    `json:"internal_port"`
	InternalIP    string `json:"internal_ip"`
	Description   string `json:"description"` // full router description, e.g. "lantern: nas-web"
	LeaseDuration int    `json:"lease_duration"`
	Enabled       bool   `json:"enabled"`
	DeviceID      *int64 `json:"device_id,omitempty"`
	LastAppliedAt int64  `json:"last_applied_at"`
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
}

const ownedMappingColumns = `id, protocol, external_port, internal_port, internal_ip, description,
	lease_duration, enabled, device_id, last_applied_at, created_at, updated_at`

func scanOwnedMapping(r rowScanner) (OwnedMapping, error) {
	var (
		m       OwnedMapping
		enabled int
		devID   sql.NullInt64
	)
	if err := r.Scan(&m.ID, &m.Protocol, &m.ExternalPort, &m.InternalPort, &m.InternalIP,
		&m.Description, &m.LeaseDuration, &enabled, &devID, &m.LastAppliedAt,
		&m.CreatedAt, &m.UpdatedAt); err != nil {
		return OwnedMapping{}, err
	}
	m.Enabled = enabled != 0
	if devID.Valid {
		m.DeviceID = &devID.Int64
	}
	return m, nil
}

// ListOwnedMappings returns every ledger row ordered by protocol, external port.
func (s *Store) ListOwnedMappings(ctx context.Context) ([]OwnedMapping, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+ownedMappingColumns+` FROM upnp_owned_mappings ORDER BY protocol, external_port`)
	if err != nil {
		return nil, fmt.Errorf("store: list owned mappings: %w", err)
	}
	defer rows.Close()
	out := []OwnedMapping{}
	for rows.Next() {
		m, err := scanOwnedMapping(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan owned mapping: %w", err)
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate owned mappings: %w", err)
	}
	return out, nil
}

// GetOwnedMapping loads one ledger row by id.
func (s *Store) GetOwnedMapping(ctx context.Context, id int64) (OwnedMapping, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+ownedMappingColumns+` FROM upnp_owned_mappings WHERE id = ?`, id)
	m, err := scanOwnedMapping(row)
	if errors.Is(err, sql.ErrNoRows) {
		return OwnedMapping{}, ErrNotFound
	}
	if err != nil {
		return OwnedMapping{}, fmt.Errorf("store: get owned mapping: %w", err)
	}
	return m, nil
}

// GetOwnedMappingByKey looks up a ledger row by (protocol, external_port).
// The boolean reports whether a row exists; a missing row is not an error.
func (s *Store) GetOwnedMappingByKey(ctx context.Context, protocol string, externalPort int) (OwnedMapping, bool, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+ownedMappingColumns+` FROM upnp_owned_mappings WHERE protocol = ? AND external_port = ?`,
		protocol, externalPort)
	m, err := scanOwnedMapping(row)
	if errors.Is(err, sql.ErrNoRows) {
		return OwnedMapping{}, false, nil
	}
	if err != nil {
		return OwnedMapping{}, false, fmt.Errorf("store: get owned mapping by key: %w", err)
	}
	return m, true, nil
}

// UpsertOwnedMapping inserts or replaces a ledger row keyed by
// (protocol, external_port). CreatedAt is preserved on update; UpdatedAt is
// always refreshed.
func (s *Store) UpsertOwnedMapping(ctx context.Context, m OwnedMapping) (OwnedMapping, error) {
	now := time.Now().Unix()
	if m.Protocol == "" {
		m.Protocol = "TCP"
	}
	if m.CreatedAt == 0 {
		m.CreatedAt = now
	}
	m.UpdatedAt = now
	enabled := 0
	if m.Enabled {
		enabled = 1
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO upnp_owned_mappings
			(protocol, external_port, internal_port, internal_ip, description, lease_duration,
			 enabled, device_id, last_applied_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(protocol, external_port) DO UPDATE SET
			internal_port   = excluded.internal_port,
			internal_ip     = excluded.internal_ip,
			description     = excluded.description,
			lease_duration  = excluded.lease_duration,
			enabled         = excluded.enabled,
			device_id       = excluded.device_id,
			last_applied_at = excluded.last_applied_at,
			updated_at      = excluded.updated_at
	`, m.Protocol, m.ExternalPort, m.InternalPort, m.InternalIP, m.Description,
		m.LeaseDuration, enabled, m.DeviceID, m.LastAppliedAt, m.CreatedAt, m.UpdatedAt)
	if err != nil {
		return OwnedMapping{}, fmt.Errorf("store: upsert owned mapping: %w", err)
	}
	out, found, err := s.GetOwnedMappingByKey(ctx, m.Protocol, m.ExternalPort)
	if err != nil {
		return OwnedMapping{}, err
	}
	if !found {
		return OwnedMapping{}, ErrNotFound
	}
	return out, nil
}

// TouchOwnedMapping updates last_applied_at (and updated_at) after a
// successful renewal or rebuild on the router.
func (s *Store) TouchOwnedMapping(ctx context.Context, id, appliedAt int64) error {
	now := time.Now().Unix()
	res, err := s.db.ExecContext(ctx,
		`UPDATE upnp_owned_mappings SET last_applied_at = ?, updated_at = ? WHERE id = ?`,
		appliedAt, now, id)
	if err != nil {
		return fmt.Errorf("store: touch owned mapping: %w", err)
	}
	return requireAffected(res, "owned mapping")
}

// DeleteOwnedMapping removes a ledger row by id.
func (s *Store) DeleteOwnedMapping(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM upnp_owned_mappings WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete owned mapping: %w", err)
	}
	return requireAffected(res, "owned mapping")
}

// DeleteOwnedMappingByKey removes a ledger row by (protocol, external_port).
func (s *Store) DeleteOwnedMappingByKey(ctx context.Context, protocol string, externalPort int) error {
	res, err := s.db.ExecContext(ctx,
		`DELETE FROM upnp_owned_mappings WHERE protocol = ? AND external_port = ?`, protocol, externalPort)
	if err != nil {
		return fmt.Errorf("store: delete owned mapping by key: %w", err)
	}
	return requireAffected(res, "owned mapping")
}

// FindDeviceIDByIP returns the id of the most recently seen LAN device currently
// using ip. Tailnet devices are excluded (port mappings target LAN hosts). It
// returns nil (and no error) when no device matches.
func (s *Store) FindDeviceIDByIP(ctx context.Context, ip string) (*int64, error) {
	if ip == "" {
		return nil, nil
	}
	var id int64
	err := s.db.QueryRowContext(ctx,
		`SELECT id FROM devices WHERE ip = ? AND network = 'lan' ORDER BY last_seen DESC, id ASC LIMIT 1`, ip).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("store: find device by ip: %w", err)
	}
	return &id, nil
}
