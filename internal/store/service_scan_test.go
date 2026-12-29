package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func TestMigration0013UpgradesV12DBWithData(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v12.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	gw, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "HGW", IsGateway: true,
		Type: scanner.TypeRouter, Online: true, OpenPorts: []int{80, 443},
	})
	if err != nil {
		t.Fatal(err)
	}
	tn, err := st.UpsertDevice(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nDev1", IP: "100.64.0.9", Hostname: "dev1", OS: "linux",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Roll back to v12: rebuild devices without the 0013 columns.
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE TABLE devices_v12 (
		id INTEGER PRIMARY KEY AUTOINCREMENT, mac TEXT NOT NULL DEFAULT '', ip TEXT NOT NULL DEFAULT '',
		hostname TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '',
		vendor TEXT NOT NULL DEFAULT '', type TEXT NOT NULL DEFAULT 'unknown', online INTEGER NOT NULL DEFAULT 0,
		is_gateway INTEGER NOT NULL DEFAULT 0, services TEXT NOT NULL DEFAULT '[]', first_seen INTEGER NOT NULL DEFAULT 0,
		last_seen INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0,
		online_since INTEGER NOT NULL DEFAULT 0, uptime_seconds INTEGER NOT NULL DEFAULT 0, disconnects INTEGER NOT NULL DEFAULT 0,
		type_source TEXT NOT NULL DEFAULT '', network TEXT NOT NULL DEFAULT 'lan', tailnet_id TEXT NOT NULL DEFAULT '',
		tailnet_dns_name TEXT NOT NULL DEFAULT '', os TEXT NOT NULL DEFAULT '', exit_node INTEGER NOT NULL DEFAULT 0,
		tags TEXT NOT NULL DEFAULT '[]', type_reason TEXT NOT NULL DEFAULT '', open_ports TEXT NOT NULL DEFAULT '[]',
		model TEXT NOT NULL DEFAULT '', type_confidence REAL NOT NULL DEFAULT 0, http_title TEXT NOT NULL DEFAULT '',
		http_server TEXT NOT NULL DEFAULT '', http_port INTEGER NOT NULL DEFAULT 0, cur_addr TEXT NOT NULL DEFAULT '',
		is_self INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO devices_v12 SELECT id, mac, ip, hostname, name, note, vendor, type, online, is_gateway, services, first_seen, last_seen, created_at, updated_at, online_since, uptime_seconds, disconnects, type_source, network, tailnet_id, tailnet_dns_name, os, exit_node, tags, type_reason, open_ports, model, type_confidence, http_title, http_server, http_port, cur_addr, is_self FROM devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`ALTER TABLE devices_v12 RENAME TO devices`); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_lan_mac ON devices(mac) WHERE network = 'lan'`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_tailnet_id ON devices(tailnet_id) WHERE network = 'tailnet'`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_self_lan ON devices(network) WHERE is_self = 1 AND network = 'lan'`,
		`CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_self_tailnet ON devices(network) WHERE is_self = 1 AND network = 'tailnet'`,
	} {
		if _, err := st.DB().Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version = 13`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v12 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 14 {
		t.Fatalf("schema version = %d, want 14", version)
	}
	// Existing rows get 0 / no mdns services and keep their data.
	gotGW, err := st2.GetDevice(ctx, gw.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotGW.PortsScannedAt != 0 || len(gotGW.MDNSServices) != 0 || len(gotGW.OpenPorts) != 2 || !gotGW.IsGateway {
		t.Errorf("gateway after upgrade = %+v", gotGW)
	}
	gotTN, err := st2.GetDevice(ctx, tn.ID)
	if err != nil || gotTN.TailnetID != "nDev1" || gotTN.PortsScannedAt != 0 || len(gotTN.MDNSServices) != 0 {
		t.Errorf("tailnet after upgrade = %+v err=%v", gotTN, err)
	}
	// New columns are writable.
	if err := st2.UpdateDeviceScanResult(ctx, gw.ID, ScanResultUpdate{
		OpenPorts: []int{80, 443, 8080}, ResetHTTP: true, HTTPTitle: "Router", HTTPServer: "nginx", HTTPPort: 80,
		PortsScannedAt: 1700000000,
		MDNSServices:   []scanner.MDNSServiceInstance{{Service: "http", Port: 80, Name: "hgw"}},
	}); err != nil {
		t.Fatal(err)
	}
	gotGW, _ = st2.GetDevice(ctx, gw.ID)
	if gotGW.PortsScannedAt != 1700000000 || gotGW.HTTPTitle != "Router" || gotGW.HTTPPort != 80 || len(gotGW.MDNSServices) != 1 {
		t.Errorf("scan result not persisted: %+v", gotGW)
	}
	// Reopen idempotent.
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	st3, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st3.Close()
	var n int
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 13`).Scan(&n); err != nil || n != 1 {
		t.Errorf("migration 13 rows = %d err=%v", n, err)
	}
}

func TestDeviceMDNSServicesAndPortsScannedAtRoundTrip(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	d, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "aa:bb:cc:11:22:33", IP: "192.168.1.88", Hostname: "mac", Services: []string{"companion-link"},
		MDNSServices:   []scanner.MDNSServiceInstance{{Service: "companion-link", Port: 49152, Name: "mac"}},
		PortsScannedAt: 1234,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.PortsScannedAt != 1234 || len(d.MDNSServices) != 1 || d.MDNSServices[0].Port != 49152 {
		t.Fatalf("upsert round trip = %+v", d)
	}
	// UpdateDeviceIdentity merges mdns services (dedup) and advances ports_scanned_at.
	if err := st.UpdateDeviceIdentity(ctx, d.ID, DeviceIdentity{
		MDNSServices:   []scanner.MDNSServiceInstance{{Service: "ssh", Port: 22, Name: "mac"}, {Service: "companion-link", Port: 49152, Name: "mac"}},
		PortsScannedAt: 5678,
	}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetDevice(ctx, d.ID)
	if got.PortsScannedAt != 5678 || len(got.MDNSServices) != 2 {
		t.Errorf("after identity update = %+v", got)
	}
	// UpdateDeviceScanResult replaces open_ports, resets HTTP and keeps mdns when nil.
	if err := st.UpdateDeviceScanResult(ctx, d.ID, ScanResultUpdate{
		OpenPorts: []int{22}, ResetHTTP: true, HTTPTitle: "Old", HTTPServer: "S", HTTPPort: 22, PortsScannedAt: 9000,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateDeviceScanResult(ctx, d.ID, ScanResultUpdate{
		OpenPorts: []int{}, ResetHTTP: true, PortsScannedAt: 9001,
	}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetDevice(ctx, d.ID)
	if len(got.OpenPorts) != 0 || got.HTTPTitle != "" || got.HTTPServer != "" || got.HTTPPort != 0 {
		t.Errorf("scan result not replaced/cleared: %+v", got)
	}
	if len(got.MDNSServices) != 2 || got.PortsScannedAt != 9001 {
		t.Errorf("mdns/ports_scanned_at lost: %+v", got)
	}
	// LAN self row: UpdateDeviceIdentity still ignores identity, but
	// UpdateDeviceScanResult records scan fields.
	_, err = st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "aa:bb:cc:dd:ee:ff", IP: "192.168.1.59", Hostname: "x99",
		Name: "本机", Type: scanner.TypeComputer, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	selfDev, err := st.GetSelfDevice(ctx, scanner.NetworkLAN)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateDeviceIdentity(ctx, selfDev.ID, DeviceIdentity{OpenPorts: []int{9999}, Hostname: "evil"}); err != nil {
		t.Fatal(err)
	}
	gotSelf, _ := st.GetDevice(ctx, selfDev.ID)
	if len(gotSelf.OpenPorts) != 0 || gotSelf.Hostname != "x99" {
		t.Errorf("self identity changed: %+v", gotSelf)
	}
	if err := st.UpdateDeviceScanResult(ctx, selfDev.ID, ScanResultUpdate{OpenPorts: []int{22, 18080}, ResetHTTP: true, PortsScannedAt: 42}); err != nil {
		t.Fatal(err)
	}
	gotSelf, _ = st.GetDevice(ctx, selfDev.ID)
	if len(gotSelf.OpenPorts) != 2 || gotSelf.PortsScannedAt != 42 || gotSelf.Hostname != "x99" || !gotSelf.IsSelf {
		t.Errorf("self scan result = %+v", gotSelf)
	}
}
