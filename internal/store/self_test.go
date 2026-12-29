package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func TestUpsertSelfDeviceAndGetSelfDevice(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()

	// No self rows yet.
	if _, err := st.GetSelfDevice(ctx, scanner.NetworkLAN); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing lan self: err=%v, want ErrNotFound", err)
	}
	if _, err := st.GetSelfDevice(ctx, scanner.NetworkTailnet); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing tailnet self: err=%v, want ErrNotFound", err)
	}

	// Create the LAN self row.
	lan, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:FA:00:00:00:01", IP: "192.168.1.59",
		Hostname: "lantern-host", Name: "本机", Vendor: "LANtern 本机",
		Type: scanner.TypeComputer, TypeReason: "LANtern 运行所在主机",
		TypeConfidence: 0.9, Online: true, IsGateway: true, // gateway is forced false
		FirstSeen: 100, LastSeen: 200,
	})
	if err != nil {
		t.Fatalf("upsert self lan: %v", err)
	}
	if lan.ID == 0 || !lan.IsSelf || lan.IsGateway || lan.MAC != "00:fa:00:00:00:01" ||
		lan.Network != scanner.NetworkLAN || lan.IP != "192.168.1.59" || !lan.Online {
		t.Fatalf("self lan row = %+v", lan)
	}
	if len(lan.Services) != 0 || lan.Services == nil {
		t.Errorf("services = %#v, want empty non-nil", lan.Services)
	}
	got, err := st.GetSelfDevice(ctx, scanner.NetworkLAN)
	if err != nil || got.ID != lan.ID || !got.IsSelf {
		t.Fatalf("get self lan = %+v err=%v", got, err)
	}
	// Normal (non-self) lookups also return it with IsSelf set.
	byMac, err := st.GetDeviceByMAC(ctx, "00:fa:00:00:00:01")
	if err != nil || !byMac.IsSelf || byMac.ID != lan.ID {
		t.Errorf("GetDeviceByMAC self = %+v err=%v", byMac, err)
	}

	// User fields survive: name custom, note, manual type pin.
	if err := st.PatchDeviceMeta(ctx, lan.ID, DeviceMetaPatch{
		Name: strptr("我的主机"), Note: strptr("书房"), Type: ptrType(scanner.TypeNAS),
	}); err != nil {
		t.Fatalf("patch meta: %v", err)
	}
	// Re-upsert with new IP/hostname/hostname: name/note/manual type kept,
	// type_reason stays the manual reason; IP updates.
	lan2, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:fa:00:00:00:01", IP: "192.168.1.105",
		Hostname: "x99-new", Name: "", Vendor: "LANtern 本机",
		Type: scanner.TypeComputer, TypeReason: "LANtern 运行所在主机",
		TypeConfidence: 0.9, Online: true, FirstSeen: 999, LastSeen: 300,
	})
	if err != nil {
		t.Fatalf("second upsert: %v", err)
	}
	if lan2.ID != lan.ID {
		t.Fatalf("self lan id changed: %d -> %d", lan.ID, lan2.ID)
	}
	if lan2.Name != "我的主机" || lan2.Note != "书房" {
		t.Errorf("user fields lost: name=%q note=%q", lan2.Name, lan2.Note)
	}
	if lan2.Type != scanner.TypeNAS || lan2.TypeSource != "manual" || lan2.TypeReason != "手动指定" {
		t.Errorf("manual type pin lost: %+v", lan2)
	}
	if lan2.IP != "192.168.1.105" || lan2.Hostname != "x99-new" {
		t.Errorf("identity not updated: ip=%q hostname=%q", lan2.IP, lan2.Hostname)
	}
	if lan2.FirstSeen != 100 || lan2.LastSeen != 300 {
		t.Errorf("first/last seen = %d/%d, want 100/300", lan2.FirstSeen, lan2.LastSeen)
	}

	// Fresh row (no manual pin): name defaults to provided name on creation.
	if err := st.DeleteDevice(ctx, lan.ID); err != nil {
		t.Fatal(err)
	}
	reborn, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:fa:00:00:00:01", IP: "192.168.1.59",
		Hostname: "lantern-host", Name: "本机", Vendor: "LANtern 本机",
		Type: scanner.TypeComputer, Online: true,
	})
	if err != nil {
		t.Fatalf("recreate self lan: %v", err)
	}
	if reborn.Name != "本机" || reborn.TypeSource == "manual" {
		t.Errorf("recreated = %+v", reborn)
	}
	// Name is preserved once set (empty incoming name does not clear it).
	reborn2, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:fa:00:00:00:01", IP: "192.168.1.59",
		Hostname: "lantern-host", Name: "", Type: scanner.TypeComputer, Online: true,
	})
	if err != nil || reborn2.Name != "本机" {
		t.Errorf("name cleared by empty upsert: %+v err=%v", reborn2, err)
	}

	// Tailnet self row: keyed by tailnet_id and the network self index.
	tn, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nSelf00000000001",
		IP: "100.64.0.101", Hostname: "lantern-host", Name: "本机",
		TailnetDNSName: "lantern-host.example-tailnet.ts.net", OS: "linux",
		Type: scanner.TypeComputer, TypeReason: "Tailscale 节点 OS=linux",
		TypeConfidence: 0.9, Services: []string{"tailscale"}, Online: true,
		FirstSeen: 100, LastSeen: 300,
	})
	if err != nil {
		t.Fatalf("upsert self tailnet: %v", err)
	}
	if tn.ID == 0 || tn.ID == reborn.ID || !tn.IsSelf || tn.Network != scanner.NetworkTailnet ||
		tn.TailnetID != "nSelf00000000001" {
		t.Fatalf("self tailnet row = %+v", tn)
	}
	if tn.MAC != "" || tn.IP != "100.64.0.101" || tn.TailnetDNSName != "lantern-host.example-tailnet.ts.net" ||
		tn.OS != "linux" || len(tn.Services) != 1 || tn.Services[0] != "tailscale" || !tn.Online {
		t.Errorf("self tailnet fields = %+v", tn)
	}
	// Same tailnet id, different IP: same row updated.
	tn2, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nSelf00000000001",
		IP: "100.64.0.102", Hostname: "lantern-host", OS: "linux",
		Type: scanner.TypeComputer, Services: []string{"tailscale"}, Online: true,
	})
	if err != nil || tn2.ID != tn.ID || tn2.IP != "100.64.0.102" {
		t.Fatalf("re-upsert self tailnet: %+v err=%v", tn2, err)
	}
	// Online -> offline transitions maintain session stats.
	tn3, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nSelf00000000001",
		IP: "100.64.0.102", Hostname: "lantern-host", OS: "linux",
		Type: scanner.TypeComputer, Services: []string{"tailscale"}, Online: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if tn3.Online || tn3.Disconnects != 1 || tn3.OnlineSince != 0 {
		t.Errorf("offline self tailnet: %+v", tn3)
	}

	// Validation: LAN self needs a valid MAC; tailnet self needs tailnet_id.
	if _, err := st.UpsertSelfDevice(ctx, scanner.Device{Network: scanner.NetworkLAN, IP: "192.168.1.59"}); err == nil {
		t.Error("expected error for self LAN without mac")
	}
	if _, err := st.UpsertSelfDevice(ctx, scanner.Device{Network: scanner.NetworkTailnet, IP: "100.64.0.1"}); err == nil {
		t.Error("expected error for self tailnet without tailnet_id")
	}
	// At most one self row per network: a second LAN self upsert with another
	// MAC updates the same row rather than inserting a duplicate.
	lan3, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "aa:bb:cc:dd:ee:01", IP: "192.168.1.59",
		Hostname: "lantern-host", Type: scanner.TypeComputer, Online: true,
	})
	if err != nil || lan3.ID != reborn.ID {
		t.Errorf("second LAN self row created: %+v err=%v (want id %d)", lan3, err, reborn.ID)
	}
	var selfCount int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM devices WHERE is_self = 1 AND network = 'lan'`).Scan(&selfCount); err != nil || selfCount != 1 {
		t.Errorf("lan self count = %d err=%v", selfCount, err)
	}
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM devices WHERE is_self = 1 AND network = 'tailnet'`).Scan(&selfCount); err != nil || selfCount != 1 {
		t.Errorf("tailnet self count = %d err=%v", selfCount, err)
	}
	// The partial unique indexes reject a raw duplicate insert.
	if _, err := st.DB().Exec(`INSERT INTO devices (mac, network, is_self) VALUES ('zz', 'lan', 1)`); err == nil {
		t.Error("duplicate self LAN row accepted by unique index")
	}
}

func TestSelfDeviceListedFirstAndIdentityUpdateSkipped(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	gw, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "router",
		IsGateway: true, Type: scanner.TypeRouter, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.18", Hostname: "pc", Online: true})
	if err != nil {
		t.Fatal(err)
	}
	lan, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:fa:00:00:00:01", IP: "192.168.1.59",
		Hostname: "lantern-host", Name: "本机", Vendor: "LANtern 本机",
		Type: scanner.TypeComputer, TypeReason: "LANtern 运行所在主机", Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tn, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "selfNode", IP: "100.64.0.101",
		Hostname: "lantern-host", Name: "本机", OS: "linux", Type: scanner.TypeComputer,
		Services: []string{"tailscale"}, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	all, err := st.ListDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("devices = %d, want 4", len(all))
	}
	// Self rows first (is_self DESC), then gateway, then LAN by IP.
	if !all[0].IsSelf || !all[1].IsSelf {
		t.Fatalf("self rows not first: %+v", all)
	}
	if all[2].ID != gw.ID || all[3].ID != pc.ID {
		t.Errorf("order after self rows = %d,%d (want gw %d, pc %d)", all[2].ID, all[3].ID, gw.ID, pc.ID)
	}
	selfIDs := map[int64]bool{all[0].ID: true, all[1].ID: true}
	if !selfIDs[lan.ID] || !selfIDs[tn.ID] {
		t.Errorf("first two rows are not the self rows: %+v", selfIDs)
	}

	// Discovery identity updates are ignored for self rows.
	if err := st.UpdateDeviceIdentity(ctx, lan.ID, DeviceIdentity{
		Hostname: "evil", Services: []string{"smb"}, Type: scanner.TypeNAS, TypeReason: "x",
		OpenPorts: []int{22}, SeenAt: 99999,
	}); err != nil {
		t.Fatalf("UpdateDeviceIdentity self: %v", err)
	}
	got, _ := st.GetDevice(ctx, lan.ID)
	if got.Hostname != "lantern-host" || len(got.Services) != 0 || got.Type != scanner.TypeComputer ||
		got.TypeReason != "LANtern 运行所在主机" || len(got.OpenPorts) != 0 {
		t.Errorf("self row modified by UpdateDeviceIdentity: %+v", got)
	}
	// Non-self rows still update normally.
	if err := st.UpdateDeviceIdentity(ctx, pc.ID, DeviceIdentity{Hostname: "pc-renamed"}); err != nil {
		t.Fatal(err)
	}
	pcGot, _ := st.GetDevice(ctx, pc.ID)
	if pcGot.Hostname != "pc-renamed" {
		t.Errorf("normal identity update broken: %+v", pcGot)
	}
}

func TestUpsertSelfDevicePromotesExistingRow(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	// A pre-existing normal LAN row with the host's MAC (e.g. imported or
	// manually created) is promoted instead of violating the MAC unique index.
	old, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:fa:00:00:00:01", IP: "192.168.1.59", Hostname: "old-name",
		Name: "保留的名字", Note: "备注", Vendor: "Some Vendor", Type: scanner.TypeComputer,
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:fa:00:00:00:01", IP: "192.168.1.59",
		Hostname: "lantern-host", Name: "本机", Vendor: "LANtern 本机",
		Type: scanner.TypeComputer, TypeReason: "LANtern 运行所在主机", Online: true,
	})
	if err != nil {
		t.Fatalf("promote: %v", err)
	}
	if got.ID != old.ID || !got.IsSelf {
		t.Fatalf("not promoted in place: %+v (old id %d)", got, old.ID)
	}
	if got.Name != "保留的名字" || got.Note != "备注" {
		t.Errorf("user fields lost on promote: %+v", got)
	}
	if got.Vendor != "LANtern 本机" || got.Hostname != "lantern-host" {
		t.Errorf("identity not updated on promote: %+v", got)
	}

	// Same for tailnet: a normal tailnet row with the Self ID is promoted.
	tnOld, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nSelf", IP: "100.64.0.101",
		Hostname: "old", OS: "linux",
	})
	if err != nil {
		t.Fatal(err)
	}
	tnGot, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nSelf", IP: "100.64.0.101",
		Hostname: "lantern-host", OS: "linux", Type: scanner.TypeComputer,
		Services: []string{"tailscale"}, Online: true,
	})
	if err != nil {
		t.Fatalf("promote tailnet: %v", err)
	}
	if tnGot.ID != tnOld.ID || !tnGot.IsSelf {
		t.Errorf("tailnet not promoted in place: %+v (old id %d)", tnGot, tnOld.ID)
	}
}

func TestMigration0012UpgradesV11DBWithData(t *testing.T) {
	// Build a DB at v12 with devices/links/merges, roll back the 0012
	// artifacts (rebuild devices without is_self, drop the self indexes and
	// the migration row), reopen and verify the upgrade keeps all data,
	// defaults is_self to 0, creates the self indexes, and is idempotent.
	path := filepath.Join(t.TempDir(), "v11.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	realIPad, randIPad, tn := seedMergeDevices(t, st)
	if _, _, err := st.SetManualLink(ctx, realIPad.ID, tn.ID, "升级前关联", 100); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SetManualMerge(ctx, realIPad.ID, randIPad.ID, "升级前合并", 100); err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDeviceEventAt(ctx, realIPad.ID, "seen", "首次发现", "", 1000); err != nil {
		t.Fatal(err)
	}
	// Roll back 0012: rebuild devices without is_self, drop indexes + row.
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP INDEX IF EXISTS idx_devices_self_lan`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP INDEX IF EXISTS idx_devices_self_tailnet`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE TABLE devices_v11 (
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
		http_server TEXT NOT NULL DEFAULT '', http_port INTEGER NOT NULL DEFAULT 0, cur_addr TEXT NOT NULL DEFAULT '')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO devices_v11 SELECT id, mac, ip, hostname, name, note, vendor, type, online, is_gateway, services, first_seen, last_seen, created_at, updated_at, online_since, uptime_seconds, disconnects, type_source, network, tailnet_id, tailnet_dns_name, os, exit_node, tags, type_reason, open_ports, model, type_confidence, http_title, http_server, http_port, cur_addr FROM devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`ALTER TABLE devices_v11 RENAME TO devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_lan_mac ON devices(mac) WHERE network = 'lan'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_tailnet_id ON devices(tailnet_id) WHERE network = 'tailnet'`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version IN (12, 13)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v11 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 15 {
		t.Fatalf("schema version = %d, want 15", version)
	}
	// Existing rows default is_self = 0 and keep their data.
	gotReal, err := st2.GetDevice(ctx, realIPad.ID)
	if err != nil || gotReal.IsSelf || gotReal.MAC != "00:03:93:00:00:01" || gotReal.Model != "J617AP" {
		t.Errorf("real ipad lost/changed: %+v err=%v", gotReal, err)
	}
	if len(gotReal.MergedDevices) != 1 || gotReal.MergedDevices[0].ID != randIPad.ID {
		t.Errorf("merge lost after upgrade: %+v", gotReal.MergedDevices)
	}
	gotTN, err := st2.GetDevice(ctx, tn.ID)
	if err != nil || gotTN.IsSelf || gotTN.TailnetID != tn.TailnetID {
		t.Errorf("tailnet lost: %+v err=%v", gotTN, err)
	}
	link, err := st2.GetActiveLinkForDevice(ctx, tn.ID)
	if err != nil || link.LanDeviceID != realIPad.ID || link.Source != scanner.LinkSourceManual {
		t.Errorf("link lost: %+v err=%v", link, err)
	}
	var events int
	_ = st2.DB().QueryRow(`SELECT COUNT(*) FROM device_events WHERE device_id = ?`, realIPad.ID).Scan(&events)
	if events != 1 {
		t.Errorf("device_events = %d, want 1", events)
	}
	var nonSelf int
	_ = st2.DB().QueryRow(`SELECT COUNT(*) FROM devices WHERE is_self <> 0`).Scan(&nonSelf)
	if nonSelf != 0 {
		t.Errorf("existing rows with is_self <> 0: %d", nonSelf)
	}
	// The self row can be created and is unique per network.
	lan, err := st2.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:fa:00:00:00:01", IP: "192.168.1.59",
		Hostname: "lantern-host", Name: "本机", Type: scanner.TypeComputer, Online: true,
	})
	if err != nil || !lan.IsSelf {
		t.Fatalf("self row after upgrade: %+v err=%v", lan, err)
	}
	if _, err := st2.DB().Exec(`INSERT INTO devices (mac, network, is_self) VALUES ('aa:bb:cc:dd:ee:ff', 'lan', 1)`); err == nil {
		t.Error("duplicate self lan row accepted after upgrade")
	}
	// First tailnet self row is accepted; a second one is rejected.
	if _, err := st2.DB().Exec(`INSERT INTO devices (mac, network, is_self, tailnet_id) VALUES ('', 'tailnet', 1, 'nSelfUpgrade')`); err != nil {
		t.Fatalf("first self tailnet row rejected: %v", err)
	}
	if _, err := st2.DB().Exec(`INSERT INTO devices (mac, network, is_self, tailnet_id) VALUES ('', 'tailnet', 1, 'nSelfUpgrade2')`); err == nil {
		t.Error("duplicate self tailnet row accepted after upgrade")
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen: migration 12 is idempotent, self row persisted, single row.
	st3, err := Open(path)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer st3.Close()
	var n int
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 12`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 12 rows = %d err=%v", n, err)
	}
	self, err := st3.GetSelfDevice(ctx, scanner.NetworkLAN)
	if err != nil || self.ID != lan.ID || !self.IsSelf {
		t.Errorf("persisted self row = %+v err=%v", self, err)
	}
}

func ptrType(t scanner.DeviceType) *scanner.DeviceType { return &t }
