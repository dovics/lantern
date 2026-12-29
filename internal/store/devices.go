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

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("store: not found")

const deviceColumns = `id, mac, ip, hostname, name, note, vendor, type, online, is_gateway, is_self, services,
	first_seen, last_seen, online_since, uptime_seconds, disconnects, type_source,
	type_reason, type_confidence, open_ports, model,
	http_title, http_server, http_port,
	network, tailnet_id, tailnet_dns_name, os, exit_node, tags, cur_addr,
	ports_scanned_at, mdns_services`

// ListDevices returns all known devices (LAN and tailnet), self rows first
// (is_self DESC), then the gateway, then LAN devices sorted by IP followed by
// tailnet devices sorted by IP. The dynamic uptime fields are computed
// relative to now.
func (s *Store) ListDevices(ctx context.Context) ([]scanner.Device, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT `+deviceColumns+` FROM devices ORDER BY is_self DESC, is_gateway DESC, network ASC, ip ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("store: list devices: %w", err)
	}
	defer rows.Close()
	devices, err := scanDevices(rows)
	if err != nil {
		return nil, err
	}
	now := time.Now().Unix()
	for i := range devices {
		fillDynamicStats(&devices[i], now)
	}
	if err := s.attachLinks(ctx, devices); err != nil {
		return nil, err
	}
	if err := s.attachMerges(ctx, devices); err != nil {
		return nil, err
	}
	return devices, nil
}

// GetDevice loads one device by id.
func (s *Store) GetDevice(ctx context.Context, id int64) (scanner.Device, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM devices WHERE id = ?`, id)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return scanner.Device{}, ErrNotFound
	}
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: get device: %w", err)
	}
	fillDynamicStats(&d, time.Now().Unix())
	return s.withLinks(ctx, d)
}

// withLinks returns d with Link/LinkBlocked filled from device_links and the
// merge view fields (MergedInto/MergedDevices/MergeBlocked/GroupOnline)
// filled from device_merges.
func (s *Store) withLinks(ctx context.Context, d scanner.Device) (scanner.Device, error) {
	list := []scanner.Device{d}
	if err := s.attachLinks(ctx, list); err != nil {
		return scanner.Device{}, err
	}
	if err := s.attachMerges(ctx, list); err != nil {
		return scanner.Device{}, err
	}
	return list[0], nil
}

// GetDeviceByMAC loads one LAN device by MAC address. Tailnet devices are
// looked up by tailnet id instead (see GetDeviceByTailnetID).
func (s *Store) GetDeviceByMAC(ctx context.Context, mac string) (scanner.Device, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM devices WHERE mac = ? AND network = 'lan'`, mac)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return scanner.Device{}, ErrNotFound
	}
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: get device by mac: %w", err)
	}
	fillDynamicStats(&d, time.Now().Unix())
	return s.withLinks(ctx, d)
}

// GetDeviceByTailnetID loads one tailnet device by its stable Tailscale node
// id.
func (s *Store) GetDeviceByTailnetID(ctx context.Context, tailnetID string) (scanner.Device, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT `+deviceColumns+` FROM devices WHERE tailnet_id = ? AND network = 'tailnet'`, tailnetID)
	d, err := scanDevice(row)
	if errors.Is(err, sql.ErrNoRows) {
		return scanner.Device{}, ErrNotFound
	}
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: get device by tailnet id: %w", err)
	}
	fillDynamicStats(&d, time.Now().Unix())
	return s.withLinks(ctx, d)
}

// fillDynamicStats derives the API's uptime fields from the stored session
// and cumulative counters.
func fillDynamicStats(d *scanner.Device, now int64) {
	if d.Online && d.OnlineSince > 0 && now > d.OnlineSince {
		d.CurrentUptimeSeconds = now - d.OnlineSince
		d.UptimeSeconds += d.CurrentUptimeSeconds
	} else {
		d.CurrentUptimeSeconds = 0
	}
	if d.UptimeSeconds < 0 {
		d.UptimeSeconds = 0
	}
}

// UpsertDevice inserts a device or updates the mutable fields. LAN devices
// are keyed by MAC; tailnet devices are keyed by TailnetID (their MAC column
// is empty). User-assigned name/note are preserved on conflict. On insert, an
// online device starts its online session now. On conflict the existing
// session counters are preserved (the online flag is only flipped via the
// dedicated transition methods used by the monitor) unless the caller passes
// online and the device did not exist.
func (s *Store) UpsertDevice(ctx context.Context, d scanner.Device) (scanner.Device, error) {
	network := scanner.NormalizeNetwork(d.Network)
	d.Network = network
	if network == scanner.NetworkTailnet {
		d.MAC = ""
		if strings.TrimSpace(d.TailnetID) == "" {
			return scanner.Device{}, fmt.Errorf("store: upsert tailnet device: tailnet_id is required")
		}
	} else if d.MAC == "" {
		return scanner.Device{}, fmt.Errorf("store: upsert device: mac is required")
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
	mdnsServices, err := json.Marshal(nonNilMDNSServices(d.MDNSServices))
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: marshal mdns_services: %w", err)
	}
	onlineSince := int64(0)
	if d.Online {
		onlineSince = now
	}
	typeSource := d.TypeSource
	if typeSource == "" {
		typeSource = "auto"
	}
	conflict := "ON CONFLICT(mac) WHERE network = 'lan'"
	if network == scanner.NetworkTailnet {
		conflict = "ON CONFLICT(tailnet_id) WHERE network = 'tailnet'"
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO devices (mac, ip, hostname, name, note, vendor, type, online, is_gateway, services,
			first_seen, last_seen, online_since, uptime_seconds, disconnects, type_source,
			type_reason, type_confidence, open_ports, model, http_title, http_server, http_port,
			created_at, updated_at,
			network, tailnet_id, tailnet_dns_name, os, exit_node, tags, cur_addr,
			ports_scanned_at, mdns_services)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`+conflict+` DO UPDATE SET
			ip         = CASE WHEN excluded.ip <> '' THEN excluded.ip ELSE devices.ip END,
			hostname   = CASE WHEN excluded.hostname <> '' THEN excluded.hostname ELSE devices.hostname END,
			vendor     = CASE WHEN excluded.vendor <> '' THEN excluded.vendor ELSE devices.vendor END,
			type       = CASE WHEN excluded.type <> 'unknown' AND devices.type_source <> 'manual' THEN excluded.type ELSE devices.type END,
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
			is_gateway = excluded.is_gateway,
			services   = excluded.services,
			last_seen  = MAX(devices.last_seen, excluded.last_seen),
			type_reason = CASE WHEN excluded.type_reason <> '' THEN excluded.type_reason ELSE devices.type_reason END,
			type_confidence = CASE WHEN excluded.type_confidence > 0 THEN excluded.type_confidence ELSE devices.type_confidence END,
			open_ports = CASE WHEN excluded.open_ports <> '[]' THEN excluded.open_ports ELSE devices.open_ports END,
			model      = CASE WHEN excluded.model <> '' THEN excluded.model ELSE devices.model END,
			http_title = CASE WHEN excluded.http_title <> '' THEN excluded.http_title ELSE devices.http_title END,
			http_server = CASE WHEN excluded.http_server <> '' THEN excluded.http_server ELSE devices.http_server END,
			http_port  = CASE WHEN excluded.http_port > 0 THEN excluded.http_port ELSE devices.http_port END,
			tailnet_dns_name = CASE WHEN excluded.tailnet_dns_name <> '' THEN excluded.tailnet_dns_name ELSE devices.tailnet_dns_name END,
			os         = CASE WHEN excluded.os <> '' THEN excluded.os ELSE devices.os END,
			exit_node  = excluded.exit_node,
			tags       = excluded.tags,
			cur_addr   = CASE WHEN excluded.cur_addr <> '' THEN excluded.cur_addr ELSE devices.cur_addr END,
			ports_scanned_at = CASE WHEN excluded.ports_scanned_at > 0 THEN excluded.ports_scanned_at ELSE devices.ports_scanned_at END,
			mdns_services = CASE WHEN excluded.mdns_services <> '[]' THEN excluded.mdns_services ELSE devices.mdns_services END,
			updated_at = excluded.updated_at
	`, d.MAC, d.IP, d.Hostname, d.Name, d.Note, d.Vendor, d.Type, d.Online, d.IsGateway,
		string(services), d.FirstSeen, d.LastSeen, onlineSince, typeSource,
		d.TypeReason, d.TypeConfidence, string(openPorts), d.Model,
		d.HTTPTitle, d.HTTPServer, d.HTTPPort, now, now,
		network, d.TailnetID, d.TailnetDNSName, d.OS, d.ExitNode, string(tags), d.CurAddr,
		d.PortsScannedAt, string(mdnsServices))
	if err != nil {
		return scanner.Device{}, fmt.Errorf("store: upsert device: %w", err)
	}
	if network == scanner.NetworkTailnet {
		return s.GetDeviceByTailnetID(ctx, d.TailnetID)
	}
	return s.GetDeviceByMAC(ctx, d.MAC)
}

// InsertDeviceIfMissing inserts a device when it does not exist yet and
// reports whether it was newly created. LAN devices are keyed by MAC; tailnet
// devices by TailnetID. Optional identity fields are applied from d; existing
// devices are left untouched.
func (s *Store) InsertDeviceIfMissing(ctx context.Context, d scanner.Device) (dev scanner.Device, created bool, err error) {
	network := scanner.NormalizeNetwork(d.Network)
	d.Network = network
	if network == scanner.NetworkTailnet {
		d.MAC = ""
		if strings.TrimSpace(d.TailnetID) == "" {
			return scanner.Device{}, false, fmt.Errorf("store: insert tailnet device: tailnet_id is required")
		}
		if existing, gerr := s.GetDeviceByTailnetID(ctx, d.TailnetID); gerr == nil {
			return existing, false, nil
		} else if !errors.Is(gerr, ErrNotFound) {
			return scanner.Device{}, false, gerr
		}
	} else {
		if existing, gerr := s.GetDeviceByMAC(ctx, d.MAC); gerr == nil {
			return existing, false, nil
		} else if !errors.Is(gerr, ErrNotFound) {
			return scanner.Device{}, false, gerr
		}
	}
	now := time.Now().Unix()
	if d.Type == "" {
		d.Type = scanner.TypeUnknown
	}
	if d.FirstSeen == 0 {
		d.FirstSeen = now
	}
	if d.LastSeen == 0 {
		d.LastSeen = d.FirstSeen
	}
	services, err := json.Marshal(nonNil(d.Services))
	if err != nil {
		return scanner.Device{}, false, fmt.Errorf("store: marshal services: %w", err)
	}
	tags, err := json.Marshal(nonNil(d.Tags))
	if err != nil {
		return scanner.Device{}, false, fmt.Errorf("store: marshal tags: %w", err)
	}
	openPorts, err := json.Marshal(nonNilInts(d.OpenPorts))
	if err != nil {
		return scanner.Device{}, false, fmt.Errorf("store: marshal open_ports: %w", err)
	}
	mdnsServices, err := json.Marshal(nonNilMDNSServices(d.MDNSServices))
	if err != nil {
		return scanner.Device{}, false, fmt.Errorf("store: marshal mdns_services: %w", err)
	}
	online := 0
	onlineSince := int64(0)
	if d.Online {
		online = 1
		onlineSince = now
	}
	typeSource := d.TypeSource
	if typeSource == "" {
		typeSource = "auto"
	}
	conflict := "ON CONFLICT(mac) WHERE network = 'lan'"
	if network == scanner.NetworkTailnet {
		conflict = "ON CONFLICT(tailnet_id) WHERE network = 'tailnet'"
	}
	res, err := s.db.ExecContext(ctx, `
		INSERT INTO devices (mac, ip, hostname, name, note, vendor, type, online, is_gateway, services,
			first_seen, last_seen, online_since, uptime_seconds, disconnects, type_source,
			type_reason, type_confidence, open_ports, model, http_title, http_server, http_port,
			created_at, updated_at,
			network, tailnet_id, tailnet_dns_name, os, exit_node, tags, cur_addr,
			ports_scanned_at, mdns_services)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, 0, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`+conflict+` DO NOTHING
	`, d.MAC, d.IP, d.Hostname, d.Name, d.Note, d.Vendor, d.Type, online, d.IsGateway,
		string(services), d.FirstSeen, d.LastSeen, onlineSince, typeSource,
		d.TypeReason, d.TypeConfidence, string(openPorts), d.Model,
		d.HTTPTitle, d.HTTPServer, d.HTTPPort, now, now,
		network, d.TailnetID, d.TailnetDNSName, d.OS, d.ExitNode, string(tags), d.CurAddr,
		d.PortsScannedAt, string(mdnsServices))
	if err != nil {
		return scanner.Device{}, false, fmt.Errorf("store: insert device: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		if network == scanner.NetworkTailnet {
			existing, gerr := s.GetDeviceByTailnetID(ctx, d.TailnetID)
			return existing, false, gerr
		}
		existing, gerr := s.GetDeviceByMAC(ctx, d.MAC)
		return existing, false, gerr
	}
	if network == scanner.NetworkTailnet {
		dev, err = s.GetDeviceByTailnetID(ctx, d.TailnetID)
	} else {
		dev, err = s.GetDeviceByMAC(ctx, d.MAC)
	}
	return dev, err == nil, err
}

// DeviceIdentity is the set of discovery-derived fields updated by the
// monitor when a device is observed. Empty zero values leave existing values
// unchanged (Type is only applied when non-unknown and not manually pinned).
type DeviceIdentity struct {
	IP        string
	Hostname  string
	Vendor    string
	Type      scanner.DeviceType
	Services  []string
	IsGateway *bool
	// SeenAt, when non-zero, advances last_seen (never backwards).
	SeenAt int64
	// Tailnet metadata; empty/nil values leave existing values unchanged.
	TailnetDNSName string
	OS             string
	ExitNode       *bool
	Tags           []string
	// CurAddr, when non-nil, replaces the stored Tailscale CurAddr (a pointer
	// so an empty string can clear it when the connection switches to relay;
	// nil leaves the existing value unchanged).
	CurAddr *string
	// Model is the UPnP/mDNS model name (empty leaves the existing value).
	Model string
	// TypeReason / TypeConfidence describe the inferred Type. They are applied
	// when the device is not manually pinned; a weaker unknown observation
	// never erases an existing inferred type.
	TypeReason     string
	TypeConfidence float64
	// OpenPorts replaces the stored port fingerprint when non-nil (an empty
	// non-nil slice clears it).
	OpenPorts []int
	// HTTP fingerprint (title/server/port). Empty values leave existing values
	// unchanged; HTTPPort > 0 records which port the hint came from.
	HTTPTitle  string
	HTTPServer string
	HTTPPort   int
	// ResetHTTP, when true, clears the stored HTTP fingerprint before applying
	// HTTPTitle/HTTPServer/HTTPPort (used by a rescan so a stale hint from a
	// previously open port does not linger when the new scan finds none).
	ResetHTTP bool
	// PortsScannedAt, when > 0, records the unix second of the latest port
	// fingerprint (0 leaves it unchanged).
	PortsScannedAt int64
	// MDNSServices, when non-nil, is merged into the stored mDNS service
	// instances (deduplicated, capped at 32). nil leaves them unchanged.
	MDNSServices []scanner.MDNSServiceInstance
}

// UpdateDeviceIdentity applies discovery-derived metadata to a device.
func (s *Store) UpdateDeviceIdentity(ctx context.Context, id int64, in DeviceIdentity) error {
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		return err
	}
	if d.IsSelf {
		// Self rows are maintained exclusively by UpsertSelfDevice: discovery
		// observations (mDNS/SSDP/ARP/probe) must never rewrite their identity,
		// services or online-derived metadata. Manual rescan results go through
		// UpdateDeviceScanResult instead.
		return nil
	}
	ip := d.IP
	if in.IP != "" {
		ip = in.IP
	}
	hostname := d.Hostname
	if in.Hostname != "" {
		hostname = in.Hostname
	}
	vendor := d.Vendor
	if in.Vendor != "" {
		vendor = in.Vendor
	}
	devType := d.Type
	typeReason := d.TypeReason
	typeConfidence := d.TypeConfidence
	if d.TypeSource != "manual" && in.Type != "" {
		if in.Type != scanner.TypeUnknown {
			devType = in.Type
		} else if d.Type != scanner.TypeUnknown {
			// A weaker observation (e.g. bare ARP) must not erase a previously
			// inferred type or its explanation.
			in.TypeReason = ""
		}
		if in.TypeReason != "" {
			typeReason = in.TypeReason
			typeConfidence = in.TypeConfidence
			if in.Type == scanner.TypeUnknown {
				typeConfidence = 0
			}
		}
	}
	services := scanner.MergeServices(d.Services, in.Services)
	if services == nil {
		services = []string{}
	}
	isGateway := d.IsGateway
	if in.IsGateway != nil {
		isGateway = *in.IsGateway
	}
	lastSeen := d.LastSeen
	if in.SeenAt > lastSeen {
		lastSeen = in.SeenAt
	}
	tailnetDNSName := d.TailnetDNSName
	if in.TailnetDNSName != "" {
		tailnetDNSName = in.TailnetDNSName
	}
	osName := d.OS
	if in.OS != "" {
		osName = in.OS
	}
	exitNode := d.ExitNode
	if in.ExitNode != nil {
		exitNode = *in.ExitNode
	}
	tags := d.Tags
	if in.Tags != nil {
		tags = in.Tags
	}
	curAddr := d.CurAddr
	if in.CurAddr != nil {
		curAddr = strings.TrimSpace(*in.CurAddr)
	}
	model := d.Model
	if in.Model != "" {
		model = in.Model
	}
	openPorts := d.OpenPorts
	if in.OpenPorts != nil {
		openPorts = in.OpenPorts
	}
	httpTitle, httpServer, httpPort := d.HTTPTitle, d.HTTPServer, d.HTTPPort
	if in.ResetHTTP {
		httpTitle, httpServer, httpPort = "", "", 0
	}
	if in.HTTPTitle != "" {
		httpTitle = in.HTTPTitle
	}
	if in.HTTPServer != "" {
		httpServer = in.HTTPServer
	}
	if in.HTTPPort > 0 {
		httpPort = in.HTTPPort
	}
	portsScannedAt := d.PortsScannedAt
	if in.PortsScannedAt > 0 {
		portsScannedAt = in.PortsScannedAt
	}
	mdnsServices := d.MDNSServices
	if in.MDNSServices != nil {
		mdnsServices = scanner.MergeMDNSServices(d.MDNSServices, in.MDNSServices)
	}
	svcJSON, err := json.Marshal(services)
	if err != nil {
		return fmt.Errorf("store: marshal services: %w", err)
	}
	tagsJSON, err := json.Marshal(nonNil(tags))
	if err != nil {
		return fmt.Errorf("store: marshal tags: %w", err)
	}
	portsJSON, err := json.Marshal(nonNilInts(openPorts))
	if err != nil {
		return fmt.Errorf("store: marshal open_ports: %w", err)
	}
	mdnsJSON, err := json.Marshal(nonNilMDNSServices(mdnsServices))
	if err != nil {
		return fmt.Errorf("store: marshal mdns_services: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE devices SET ip = ?, hostname = ?, vendor = ?, type = ?, type_reason = ?, type_confidence = ?,
			services = ?, open_ports = ?, model = ?, http_title = ?, http_server = ?, http_port = ?, is_gateway = ?,
			last_seen = ?, updated_at = ?, tailnet_dns_name = ?, os = ?, exit_node = ?, tags = ?, cur_addr = ?,
			ports_scanned_at = ?, mdns_services = ? WHERE id = ?`,
		ip, hostname, vendor, devType, typeReason, typeConfidence, string(svcJSON), string(portsJSON),
		model, httpTitle, httpServer, httpPort, isGateway, lastSeen, time.Now().Unix(),
		tailnetDNSName, osName, exitNode, string(tagsJSON), curAddr,
		portsScannedAt, string(mdnsJSON), id)
	if err != nil {
		return fmt.Errorf("store: update device identity: %w", err)
	}
	return nil
}

// ScanResultUpdate carries the port-scan result columns written by
// UpdateDeviceScanResult (used by POST /api/services/rescan, including the
// LAN self row whose identity UpdateDeviceIdentity intentionally ignores).
type ScanResultUpdate struct {
	// OpenPorts, when non-nil, replaces the stored port fingerprint (an empty
	// non-nil slice clears it). nil leaves it unchanged.
	OpenPorts []int
	// HTTP fingerprint. ResetHTTP clears the stored hint before applying the
	// non-empty title/server/port below.
	ResetHTTP  bool
	HTTPTitle  string
	HTTPServer string
	HTTPPort   int
	// PortsScannedAt, when > 0, records the scan completion time (unix s).
	PortsScannedAt int64
	// MDNSServices, when non-nil, is merged into the stored instances.
	MDNSServices []scanner.MDNSServiceInstance
}

// UpdateDeviceScanResult applies a port scan result (open_ports, http_*,
// ports_scanned_at, optional mdns_services merge) to any device row, including
// the LAN self row, without touching its identity fields.
func (s *Store) UpdateDeviceScanResult(ctx context.Context, id int64, in ScanResultUpdate) error {
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		return err
	}
	openPorts := d.OpenPorts
	if in.OpenPorts != nil {
		openPorts = in.OpenPorts
	}
	httpTitle, httpServer, httpPort := d.HTTPTitle, d.HTTPServer, d.HTTPPort
	if in.ResetHTTP {
		httpTitle, httpServer, httpPort = "", "", 0
	}
	if in.HTTPTitle != "" {
		httpTitle = in.HTTPTitle
	}
	if in.HTTPServer != "" {
		httpServer = in.HTTPServer
	}
	if in.HTTPPort > 0 {
		httpPort = in.HTTPPort
	}
	portsScannedAt := d.PortsScannedAt
	if in.PortsScannedAt > 0 {
		portsScannedAt = in.PortsScannedAt
	}
	mdnsServices := d.MDNSServices
	if in.MDNSServices != nil {
		mdnsServices = scanner.MergeMDNSServices(d.MDNSServices, in.MDNSServices)
	}
	portsJSON, err := json.Marshal(nonNilInts(openPorts))
	if err != nil {
		return fmt.Errorf("store: marshal open_ports: %w", err)
	}
	mdnsJSON, err := json.Marshal(nonNilMDNSServices(mdnsServices))
	if err != nil {
		return fmt.Errorf("store: marshal mdns_services: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE devices SET open_ports = ?, http_title = ?, http_server = ?, http_port = ?,
			ports_scanned_at = ?, mdns_services = ?, updated_at = ? WHERE id = ?`,
		string(portsJSON), httpTitle, httpServer, httpPort, portsScannedAt, string(mdnsJSON), time.Now().Unix(), d.ID)
	if err != nil {
		return fmt.Errorf("store: update device scan result: %w", err)
	}
	return nil
}

// applyScanResultFields is kept for reference by self-row callers; it is not
// used by UpdateDeviceIdentity (which ignores self rows entirely).
func (s *Store) applyScanResultFields(ctx context.Context, d scanner.Device, in DeviceIdentity) error {
	openPorts := d.OpenPorts
	if in.OpenPorts != nil {
		openPorts = in.OpenPorts
	}
	httpTitle, httpServer, httpPort := d.HTTPTitle, d.HTTPServer, d.HTTPPort
	if in.ResetHTTP {
		httpTitle, httpServer, httpPort = "", "", 0
	}
	if in.HTTPTitle != "" {
		httpTitle = in.HTTPTitle
	}
	if in.HTTPServer != "" {
		httpServer = in.HTTPServer
	}
	if in.HTTPPort > 0 {
		httpPort = in.HTTPPort
	}
	portsScannedAt := d.PortsScannedAt
	if in.PortsScannedAt > 0 {
		portsScannedAt = in.PortsScannedAt
	}
	mdnsServices := d.MDNSServices
	if in.MDNSServices != nil {
		mdnsServices = scanner.MergeMDNSServices(d.MDNSServices, in.MDNSServices)
	}
	portsJSON, err := json.Marshal(nonNilInts(openPorts))
	if err != nil {
		return fmt.Errorf("store: marshal open_ports: %w", err)
	}
	mdnsJSON, err := json.Marshal(nonNilMDNSServices(mdnsServices))
	if err != nil {
		return fmt.Errorf("store: marshal mdns_services: %w", err)
	}
	_, err = s.db.ExecContext(ctx, `
		UPDATE devices SET open_ports = ?, http_title = ?, http_server = ?, http_port = ?,
			ports_scanned_at = ?, mdns_services = ?, updated_at = ? WHERE id = ?`,
		string(portsJSON), httpTitle, httpServer, httpPort, portsScannedAt, string(mdnsJSON), time.Now().Unix(), d.ID)
	if err != nil {
		return fmt.Errorf("store: update scan result fields: %w", err)
	}
	return nil
}

func nonNilMDNSServices(s []scanner.MDNSServiceInstance) []scanner.MDNSServiceInstance {
	if s == nil {
		return []scanner.MDNSServiceInstance{}
	}
	return s
}

// SetOnline marks a device online or offline and maintains the session
// counters. It is idempotent: calling it with the current state is a no-op
// that only advances last_seen when online is true. Returns whether the state
// changed and the updated device.
func (s *Store) SetOnline(ctx context.Context, id int64, online bool, at int64) (bool, scanner.Device, error) {
	if at == 0 {
		at = time.Now().Unix()
	}
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		return false, scanner.Device{}, err
	}
	if d.Online == online {
		if online && at > d.LastSeen {
			if _, err := s.db.ExecContext(ctx,
				`UPDATE devices SET last_seen = ?, updated_at = ? WHERE id = ?`, at, at, id); err != nil {
				return false, scanner.Device{}, fmt.Errorf("store: touch last_seen: %w", err)
			}
		}
		updated, gerr := s.GetDevice(ctx, id)
		return false, updated, gerr
	}
	if online {
		_, err = s.db.ExecContext(ctx, `
			UPDATE devices SET online = 1, online_since = ?, last_seen = MAX(last_seen, ?), updated_at = ? WHERE id = ?`,
			at, at, at, id)
	} else {
		// Close the current session: add (at - online_since) to cumulative
		// uptime and count the disconnect. Guard against clock skew.
		_, err = s.db.ExecContext(ctx, `
			UPDATE devices SET
				online = 0,
				uptime_seconds = uptime_seconds + MAX(0, ? - CASE WHEN online_since > 0 THEN online_since ELSE ? END),
				online_since = 0,
				disconnects = disconnects + 1,
				updated_at = ?
			WHERE id = ?`, at, at, at, id)
	}
	if err != nil {
		return false, scanner.Device{}, fmt.Errorf("store: set online: %w", err)
	}
	updated, gerr := s.GetDevice(ctx, id)
	return true, updated, gerr
}

// RecordIP records an IP association in the history table and updates the
// device's current IP. Returns changed=true when the device's current IP was
// non-empty and different (an IP change for the same MAC).
func (s *Store) RecordIP(ctx context.Context, deviceID int64, ip string, at int64) (changed bool, oldIP string, err error) {
	if ip == "" {
		return false, "", nil
	}
	if at == 0 {
		at = time.Now().Unix()
	}
	d, err := s.GetDevice(ctx, deviceID)
	if err != nil {
		return false, "", err
	}
	oldIP = d.IP
	changed = oldIP != "" && oldIP != ip
	// Backfill the previous IP into history when it was never recorded (e.g.
	// the device was created through UpsertDevice / the API / demo seed).
	if changed {
		// The old IP was last seen just before the change.
		prevSeen := at - 1
		if at <= 0 {
			prevSeen = d.LastSeen
		}
		backfillFirst := d.FirstSeen
		if backfillFirst > prevSeen {
			backfillFirst = prevSeen
		}
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO device_ips (device_id, ip, first_seen, last_seen) VALUES (?, ?, ?, ?)
			ON CONFLICT(device_id, ip) DO UPDATE SET last_seen = MAX(last_seen, excluded.last_seen)
		`, deviceID, oldIP, backfillFirst, prevSeen); err != nil {
			return false, oldIP, fmt.Errorf("store: backfill ip history: %w", err)
		}
	}
	if _, err := s.db.ExecContext(ctx, `
		INSERT INTO device_ips (device_id, ip, first_seen, last_seen) VALUES (?, ?, ?, ?)
		ON CONFLICT(device_id, ip) DO UPDATE SET last_seen = MAX(last_seen, excluded.last_seen)
	`, deviceID, ip, at, at); err != nil {
		return false, oldIP, fmt.Errorf("store: record ip history: %w", err)
	}
	if oldIP != ip {
		if _, err := s.db.ExecContext(ctx,
			`UPDATE devices SET ip = ?, updated_at = ? WHERE id = ?`, ip, at, deviceID); err != nil {
			return false, oldIP, fmt.Errorf("store: update device ip: %w", err)
		}
	}
	return changed, oldIP, nil
}

// IPHistoryEntry is one row of a device's IP history.
type IPHistoryEntry struct {
	IP        string `json:"ip"`
	FirstSeen int64  `json:"first_seen"`
	LastSeen  int64  `json:"last_seen"`
}

// ListDeviceIPs returns the IP history for a device, most recent first.
func (s *Store) ListDeviceIPs(ctx context.Context, deviceID int64) ([]IPHistoryEntry, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT ip, first_seen, last_seen FROM device_ips WHERE device_id = ? ORDER BY last_seen DESC, ip ASC`, deviceID)
	if err != nil {
		return nil, fmt.Errorf("store: list device ips: %w", err)
	}
	defer rows.Close()
	out := []IPHistoryEntry{}
	for rows.Next() {
		var e IPHistoryEntry
		if err := rows.Scan(&e.IP, &e.FirstSeen, &e.LastSeen); err != nil {
			return nil, fmt.Errorf("store: scan device ip: %w", err)
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// UpdateDeviceMeta updates a device's user-assigned name and note (both
// overwritten; kept for compatibility).
func (s *Store) UpdateDeviceMeta(ctx context.Context, id int64, name, note string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE devices SET name = ?, note = ?, updated_at = ? WHERE id = ?`,
		name, note, time.Now().Unix(), id)
	if err != nil {
		return fmt.Errorf("store: update device meta: %w", err)
	}
	return requireAffected(res, "device")
}

// DeviceMetaPatch carries optional metadata updates. Nil fields are left
// unchanged.
type DeviceMetaPatch struct {
	Name *string
	Note *string
	Type *scanner.DeviceType
}

// PatchDeviceMeta applies a partial metadata update. Updating Type marks the
// type as manually pinned so auto-inference will not override it.
func (s *Store) PatchDeviceMeta(ctx context.Context, id int64, p DeviceMetaPatch) error {
	d, err := s.GetDevice(ctx, id)
	if err != nil {
		return err
	}
	name, note, devType, typeSource := d.Name, d.Note, d.Type, d.TypeSource
	typeReason, typeConfidence := d.TypeReason, d.TypeConfidence
	if p.Name != nil {
		name = *p.Name
	}
	if p.Note != nil {
		note = *p.Note
	}
	if p.Type != nil {
		if !scanner.ValidDeviceType(*p.Type) {
			return fmt.Errorf("store: invalid device type %q", *p.Type)
		}
		devType = *p.Type
		typeSource = "manual"
		typeReason = "手动指定"
		typeConfidence = 1
	}
	_, err = s.db.ExecContext(ctx,
		`UPDATE devices SET name = ?, note = ?, type = ?, type_source = ?, type_reason = ?, type_confidence = ?, updated_at = ? WHERE id = ?`,
		name, note, devType, typeSource, typeReason, typeConfidence, time.Now().Unix(), id)
	if err != nil {
		return fmt.Errorf("store: patch device meta: %w", err)
	}
	return nil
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
		isSelf              int
		services            string
		firstSeen, lastSeen int64
		onlineSince         int64
		uptime              int64
		disconnects         int
		typeSource          string
		network             string
		tailnetID           string
		tailnetDNSName      string
		osName              string
		exitNode            int
		tags                string
		openPorts           string
		portsScannedAt      int64
		mdnsServices        string
	)
	err := r.Scan(&d.ID, &d.MAC, &d.IP, &d.Hostname, &d.Name, &d.Note, &d.Vendor, &d.Type,
		&online, &gateway, &isSelf, &services, &firstSeen, &lastSeen,
		&onlineSince, &uptime, &disconnects, &typeSource,
		&d.TypeReason, &d.TypeConfidence, &openPorts, &d.Model,
		&d.HTTPTitle, &d.HTTPServer, &d.HTTPPort,
		&network, &tailnetID, &tailnetDNSName, &osName, &exitNode, &tags, &d.CurAddr,
		&portsScannedAt, &mdnsServices)
	if err != nil {
		return scanner.Device{}, err
	}
	d.Online = online != 0
	d.IsGateway = gateway != 0
	d.IsSelf = isSelf != 0
	d.FirstSeen = firstSeen
	d.LastSeen = lastSeen
	d.OnlineSince = onlineSince
	d.UptimeSeconds = uptime
	d.Disconnects = disconnects
	d.TypeSource = typeSource
	d.Network = scanner.NormalizeNetwork(network)
	d.TailnetID = tailnetID
	d.TailnetDNSName = tailnetDNSName
	d.OS = osName
	d.ExitNode = exitNode != 0
	if tags != "" {
		_ = json.Unmarshal([]byte(tags), &d.Tags)
	}
	if services != "" {
		_ = json.Unmarshal([]byte(services), &d.Services)
	}
	d.Services = nonNil(d.Services)
	if openPorts != "" {
		_ = json.Unmarshal([]byte(openPorts), &d.OpenPorts)
	}
	d.OpenPorts = nonNilInts(d.OpenPorts)
	d.PortsScannedAt = portsScannedAt
	if mdnsServices != "" {
		_ = json.Unmarshal([]byte(mdnsServices), &d.MDNSServices)
	}
	if len(d.MDNSServices) == 0 {
		d.MDNSServices = nil
	}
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

func nonNilInts(s []int) []int {
	if s == nil {
		return []int{}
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
