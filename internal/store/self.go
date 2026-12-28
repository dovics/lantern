package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// GetSelfDevice loads the LANtern host's own ("本机") device row for the given
// network ("lan" or "tailnet"). It returns ErrNotFound when no self row exists
// for that network yet (the monitor creates it on startup).
func (s *Store) GetSelfDevice(ctx context.Context, network string) (scanner.Device, error) {
	network = scanner.NormalizeNetwork(network)
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM devices WHERE is_self = 1 AND network = ?`, network)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return scanner.Device{}, ErrNotFound
	}
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: get self device: %w", err)
	}
	fillDynamicStats(&d, time.Now().Unix())
	return s.withLinks(ctx, d)
}

// UpsertSelfDevice inserts or updates the single self row for d.Network (the
// partial unique indexes on (network) WHERE is_self = 1 are the conflict key).
//
// User-owned fields survive every sync: name is only written on first insert
// (or when still empty), note is never touched, and a manually pinned type
// (type_source = "manual") keeps its type/type_reason/type_confidence. The
// self flag is always 1 and is_gateway is always 0. Online state follows d
// with the same session counters as UpsertDevice. The returned device carries
// its current link view.
//
// If a non-self row already exists with the same LAN MAC (or the same tailnet
// id) and no self row exists yet, that row is promoted to the self row instead
// of failing on the MAC/tailnet_id unique index.
func (s *Store) UpsertSelfDevice(ctx context.Context, d scanner.Device) (scanner.Device, error) {
	network := scanner.NormalizeNetwork(d.Network)
	d.Network = network
	if network == scanner.NetworkTailnet {
		d.MAC = ""
		if strings.TrimSpace(d.TailnetID) == "" {
			return scanner.Device{}, fmt.Errorf("store: upsert self tailnet device: tailnet_id is required")
		}
	} else {
		mac, err := scanner.NormalizeMAC(d.MAC)
		if err != nil || mac == "" {
			return scanner.Device{}, fmt.Errorf("store: upsert self lan device: valid mac is required")
		}
		d.MAC = mac
	}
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
	tags, err := json.Marshal(nonNil(d.Tags))
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: marshal tags: %w", err)
	}
	openPorts, err := json.Marshal(nonNilInts(d.OpenPorts))
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: marshal open_ports: %w", err)
	}
	onlineSince := int64(0)
	if d.Online {
		onlineSince = now
	}
	typeSource := d.TypeSource
	if typeSource == "" {
		typeSource = "auto"
	}

	// Promote a pre-existing non-self row with the same identity key when no
	// self row exists yet (legacy databases / manually created rows).
	if _, gerr := s.GetSelfDevice(ctx, network); errors.Is(gerr, ErrNotFound) {
		var existing scanner.Device
		var ferr error
		if network == scanner.NetworkTailnet {
			existing, ferr = s.GetDeviceByTailnetID(ctx, d.TailnetID)
		} else {
			existing, ferr = s.GetDeviceByMAC(ctx, d.MAC)
		}
		if ferr == nil && existing.ID > 0 && !existing.IsSelf {
			if _, uerr := s.db.ExecContext(ctx,
				`UPDATE devices SET is_self = 1, is_gateway = 0, updated_at = ? WHERE id = ?`,
				now, existing.ID); uerr != nil {
				return scanner.Device{}, fmt.Errorf("store: promote existing device to self: %w", uerr)
			}
		}
	}

	conflict := "ON CONFLICT(network) WHERE is_self = 1 AND network = 'lan'"
	if network == scanner.NetworkTailnet {
		conflict = "ON CONFLICT(network) WHERE is_self = 1 AND network = 'tailnet'"
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO devices (mac, ip, hostname, name, note, vendor, type, online, is_gateway, is_self, services,
			first_seen, last_seen, online_since, uptime_seconds, disconnects, type_source,
			type_reason, type_confidence, open_ports, model, http_title, http_server, http_port,
			created_at, updated_at,
			network, tailnet_id, tailnet_dns_name, os, exit_node, tags, cur_addr)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, 1, ?, ?, ?, ?, 0, 0, ?, ?, ?, ?, '', '', '', 0, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`+conflict+` DO UPDATE SET
			mac        = CASE WHEN excluded.mac <> '' THEN excluded.mac ELSE devices.mac END,
			ip         = CASE WHEN excluded.ip <> '' THEN excluded.ip ELSE devices.ip END,
			hostname   = CASE WHEN excluded.hostname <> '' THEN excluded.hostname ELSE devices.hostname END,
			name       = CASE WHEN devices.name = '' THEN excluded.name ELSE devices.name END,
			vendor     = CASE WHEN excluded.vendor <> '' THEN excluded.vendor ELSE devices.vendor END,
			type       = CASE WHEN devices.type_source <> 'manual' AND excluded.type <> 'unknown' THEN excluded.type ELSE devices.type END,
			type_source = CASE WHEN devices.type_source = 'manual' THEN devices.type_source ELSE excluded.type_source END,
			type_reason = CASE WHEN devices.type_source = 'manual' THEN devices.type_reason ELSE excluded.type_reason END,
			type_confidence = CASE WHEN devices.type_source = 'manual' THEN devices.type_confidence ELSE excluded.type_confidence END,
			online     = excluded.online,
			online_since = CASE
				WHEN devices.online = excluded.online THEN devices.online_since
				WHEN excluded.online = 1 THEN excluded.online_since
				ELSE 0 END,
			uptime_seconds = devices.uptime_seconds + CASE
				WHEN devices.online = 1 AND excluded.online = 0
				THEN MAX(0, CAST(strftime('%s','now') AS INTEGER) - devices.online_since)
				ELSE 0 END,
			disconnects = devices.disconnects + CASE
				WHEN devices.online = 1 AND excluded.online = 0 THEN 1 ELSE 0 END,
			is_gateway = 0,
			is_self    = 1,
			services   = excluded.services,
			last_seen  = MAX(devices.last_seen, excluded.last_seen),
			tailnet_id = CASE WHEN excluded.tailnet_id <> '' THEN excluded.tailnet_id ELSE devices.tailnet_id END,
			tailnet_dns_name = CASE WHEN excluded.tailnet_dns_name <> '' THEN excluded.tailnet_dns_name ELSE devices.tailnet_dns_name END,
			os         = CASE WHEN excluded.os <> '' THEN excluded.os ELSE devices.os END,
			exit_node  = excluded.exit_node,
			tags       = excluded.tags,
			cur_addr   = CASE WHEN excluded.cur_addr <> '' THEN excluded.cur_addr ELSE devices.cur_addr END,
			updated_at = excluded.updated_at
	`, d.MAC, d.IP, d.Hostname, d.Name, d.Note, d.Vendor, d.Type, d.Online,
		string(services), d.FirstSeen, d.LastSeen, onlineSince, typeSource,
		d.TypeReason, d.TypeConfidence, string(openPorts), now, now,
		network, d.TailnetID, d.TailnetDNSName, d.OS, d.ExitNode, string(tags), d.CurAddr)
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: upsert self device: %w", err)
	}
	return s.GetSelfDevice(ctx, network)
}
