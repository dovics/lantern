package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("store: not found")

const deviceColumns = `id, mac, ip, hostname, name, note, vendor, type, online, is_gateway, services, first_seen, last_seen`

// ListDevices returns all known devices, gateway first, then by IP.
func (s *Store) ListDevices(ctx context.Context) ([]scanner.Device, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deviceColumns+` FROM devices ORDER BY is_gateway DESC, ip ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list devices: %w", err)
	}
	defer rows.Close()
	return scanDevices(rows)
}

// GetDeviceByMAC loads one device by MAC address.
func (s *Store) GetDeviceByMAC(ctx context.Context, mac string) (scanner.Device, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM devices WHERE mac = ?`, mac)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return scanner.Device{}, ErrNotFound
	}
	return d, err
}

// UpsertDevice inserts a device keyed by MAC or updates the mutable fields.
// user-assigned name/note are preserved on conflict.
func (s *Store) UpsertDevice(ctx context.Context, d scanner.Device) (scanner.Device, error) {
	now := time.Now().Unix()
	if d.Type == "" {
		d.Type = scanner.TypeUnknown
	}
	if d.FirstSeen == 0 {
		d.FirstSeen = now
	}
	if d.LastSeen == 0 {
		d.LastSeen = now
	}
	services, err := json.Marshal(nonNil(d.Services))
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: marshal services: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO devices (mac, ip, hostname, name, note, vendor, type, online, is_gateway, services, first_seen, last_seen, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(mac) DO UPDATE SET
			ip         = CASE WHEN excluded.ip <> '' THEN excluded.ip ELSE devices.ip END,
			hostname   = CASE WHEN excluded.hostname <> '' THEN excluded.hostname ELSE devices.hostname END,
			vendor     = CASE WHEN excluded.vendor <> '' THEN excluded.vendor ELSE devices.vendor END,
			type       = CASE WHEN excluded.type <> 'unknown' THEN excluded.type ELSE devices.type END,
			online     = excluded.online,
			is_gateway = excluded.is_gateway,
			services   = excluded.services,
			last_seen  = MAX(devices.last_seen, excluded.last_seen),
			updated_at = excluded.updated_at
	`, d.MAC, d.IP, d.Hostname, d.Name, d.Note, d.Vendor, d.Type, d.Online, d.IsGateway,
		string(services), d.FirstSeen, d.LastSeen, now, now)
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: upsert device: %w", err)
	}
	return s.GetDeviceByMAC(ctx, d.MAC)
}

// UpdateDeviceMeta updates a device's user-assigned name and note.
func (s *Store) UpdateDeviceMeta(ctx context.Context, id int64, name, note string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE devices SET name = ?, note = ?, updated_at = ? WHERE id = ?`,
		name, note, time.Now().Unix(), id)
	if err != nil {
		return fmt.Errorf("store: update device meta: %w", err)
	}
	return requireAffected(res, "device")
}

// DeleteDevice removes a device and cascades its events.
func (s *Store) DeleteDevice(ctx context.Context, id int64) error {
	res, err := s.db.ExecContext(ctx, `DELETE FROM devices WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("store: delete device: %w", err)
	}
	return requireAffected(res, "device")
}

// SeedDemoDevices inserts the bundled demo topology when the devices table is
// empty. It is only meant for local demos and `LANTERN_SEED_DEMO=1`; the API
// layer decides whether to call it.
func (s *Store) SeedDemoDevices(ctx context.Context) error {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM devices`).Scan(&n); err != nil {
		return fmt.Errorf("store: count devices: %w", err)
	}
	if n > 0 {
		return nil
	}
	now := time.Now().Unix()
	demo := []scanner.Device{
		{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", Name: "主路由器", Hostname: "HG8145V5", Vendor: "Huawei", Type: scanner.TypeRouter, Online: true, IsGateway: true, FirstSeen: now - 86400*30, LastSeen: now},
		{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.59", Name: "x99", Hostname: "x99", Vendor: "ASUS", Type: scanner.TypeComputer, Online: true, FirstSeen: now - 86400*30, LastSeen: now},
		{MAC: "aa:bb:cc:00:00:03", IP: "192.168.1.79", Name: "工作站", Hostname: "workstation", Vendor: "Dell", Type: scanner.TypeComputer, Online: true, FirstSeen: now - 86400*14, LastSeen: now},
		{MAC: "aa:bb:cc:00:00:04", IP: "192.168.1.95", Name: "Pixel 9", Hostname: "pixel-9", Vendor: "Google", Type: scanner.TypePhone, Online: true, FirstSeen: now - 86400*7, LastSeen: now},
		{MAC: "aa:bb:cc:00:00:05", IP: "192.168.1.105", Name: "客厅电视", Hostname: "bravia", Vendor: "Sony", Type: scanner.TypeIoT, Online: false, FirstSeen: now - 86400*20, LastSeen: now - 7200},
		{MAC: "aa:bb:cc:00:00:06", IP: "192.168.1.107", Name: "NAS", Hostname: "synology", Vendor: "Synology", Type: scanner.TypeNAS, Online: true, Services: []string{"smb", "dsm"}, FirstSeen: now - 86400*30, LastSeen: now},
		{MAC: "aa:bb:cc:00:00:07", IP: "192.168.1.112", Name: "打印机", Hostname: "hp-mfp", Vendor: "HP", Type: scanner.TypePrinter, Online: false, FirstSeen: now - 86400*30, LastSeen: now - 86400},
	}
	for _, d := range demo {
		if _, err := s.UpsertDevice(ctx, d); err != nil {
			return err
		}
	}
	return nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanDevice(r rowScanner) (scanner.Device, error) {
	var (
		d                   scanner.Device
		online, gateway     int
		services            string
		firstSeen, lastSeen int64
	)
	err := r.Scan(&d.ID, &d.MAC, &d.IP, &d.Hostname, &d.Name, &d.Note, &d.Vendor, &d.Type,
		&online, &gateway, &services, &firstSeen, &lastSeen)
	if err != nil {
		return scanner.Device{}, err
	}
	d.Online = online != 0
	d.IsGateway = gateway != 0
	d.FirstSeen = firstSeen
	d.LastSeen = lastSeen
	if services != "" {
		_ = json.Unmarshal([]byte(services), &d.Services)
	}
	d.Services = nonNil(d.Services)
	return d, nil
}

func scanDevices(rows *sql.Rows) ([]scanner.Device, error) {
	out := []scanner.Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, fmt.Errorf("store: scan device: %w", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: iterate devices: %w", err)
	}
	return out, nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func requireAffected(res sql.Result, what string) error {
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("%s: %w", what, ErrNotFound)
	}
	return nil
}
