package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func seedLinkDevices(t *testing.T, st *Store) (lan, tn scanner.Device) {
	t.Helper()
	ctx := context.Background()
	lan, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:02:b3:00:00:01", IP: "192.168.1.115", Hostname: "dev-tm1604",
		Vendor: "Intel Corporate", Type: scanner.TypeComputer, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tn, _, err = st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nDev1", IP: "100.64.0.107",
		Hostname: "dev-tm1604", TailnetDNSName: "dev-tm1604.ts.net", OS: "linux",
		Type: scanner.TypeComputer, Online: true, CurAddr: "192.168.1.115:41641",
	})
	if err != nil {
		t.Fatal(err)
	}
	return lan, tn
}

func TestCurAddrRoundTripAndUpdate(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	lan, tn := seedLinkDevices(t, st)
	if tn.CurAddr != "192.168.1.115:41641" {
		t.Fatalf("insert cur_addr = %q", tn.CurAddr)
	}
	if lan.CurAddr != "" {
		t.Errorf("lan cur_addr = %q, want empty", lan.CurAddr)
	}
	// UpdateDeviceIdentity with a pointer replaces (including clearing).
	empty := ""
	if err := st.UpdateDeviceIdentity(ctx, tn.ID, DeviceIdentity{CurAddr: &empty}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetDevice(ctx, tn.ID)
	if got.CurAddr != "" {
		t.Errorf("cur_addr after clear = %q", got.CurAddr)
	}
	// nil leaves it unchanged.
	if err := st.UpdateDeviceIdentity(ctx, tn.ID, DeviceIdentity{SeenAt: 1}); err != nil {
		t.Fatal(err)
	}
	// UpsertDevice with empty CurAddr preserves the existing value.
	if err := st.UpdateDeviceIdentity(ctx, tn.ID, DeviceIdentity{CurAddr: strptr("10.0.0.9:41641")}); err != nil {
		t.Fatal(err)
	}
	_, err := st.UpsertDevice(ctx, scanner.Device{Network: scanner.NetworkTailnet, TailnetID: "nDev1", IP: "100.64.0.107", CurAddr: ""})
	if err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetDevice(ctx, tn.ID)
	if got.CurAddr != "10.0.0.9:41641" {
		t.Errorf("upsert cleared cur_addr: %q", got.CurAddr)
	}
}

func TestDeviceLinksReplaceAndViews(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	lan, tn := seedLinkDevices(t, st)
	lan2, err := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.102", Hostname: "pc"})
	if err != nil {
		t.Fatal(err)
	}

	// Replace inserts an automatic link; both devices expose Link views.
	changes, err := st.ReplaceDeviceLinks(ctx, []DeviceLink{{
		LanDeviceID: lan.ID, TailnetDeviceID: tn.ID,
		Source: scanner.LinkSourceAutoCurAddr, Confidence: scanner.LinkConfidenceStrong,
		Reason: "Tailscale 直连地址 192.168.1.115 与局域网 IP 一致",
	}}, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Added) != 1 || len(changes.Updated) != 0 || len(changes.Removed) != 0 {
		t.Fatalf("changes = %+v", changes)
	}
	if ids := changes.DeviceIDs(); len(ids) != 2 {
		t.Errorf("DeviceIDs = %v", ids)
	}
	// Idempotent replace: no changes.
	changes, err = st.ReplaceDeviceLinks(ctx, []DeviceLink{{
		LanDeviceID: lan.ID, TailnetDeviceID: tn.ID,
		Source: scanner.LinkSourceAutoCurAddr, Confidence: scanner.LinkConfidenceStrong,
		Reason: "Tailscale 直连地址 192.168.1.115 与局域网 IP 一致",
	}}, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if !changes.Empty() {
		t.Errorf("idempotent replace changes = %+v", changes)
	}

	// ListDevices / GetDevice fill Link with the counterpart summary.
	devs, err := st.ListDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[int64]scanner.Device{}
	for _, d := range devs {
		byID[d.ID] = d
	}
	gl, gt := byID[lan.ID], byID[tn.ID]
	if gl.Link == nil || gt.Link == nil {
		t.Fatalf("link views missing: lan=%+v tn=%+v", gl.Link, gt.Link)
	}
	if gl.Link.LinkedDeviceID != tn.ID || gl.Link.LinkedDevice.Network != scanner.NetworkTailnet ||
		gl.Link.LinkedDevice.IP != "100.64.0.107" || gl.Link.LinkedDevice.OS != "linux" {
		t.Errorf("lan link = %+v", gl.Link)
	}
	if gt.Link.LinkedDeviceID != lan.ID || gt.Link.LinkedDevice.MAC != "00:02:b3:00:00:01" ||
		gt.Link.LinkedDevice.Hostname != "dev-tm1604" || gt.Link.LinkedDevice.Type != scanner.TypeComputer {
		t.Errorf("tailnet link = %+v", gt.Link)
	}
	one, err := st.GetDevice(ctx, lan.ID)
	if err != nil || one.Link == nil || one.Link.ID != gl.Link.ID {
		t.Errorf("GetDevice link = %+v err=%v", one.Link, err)
	}
	byMAC, err := st.GetDeviceByMAC(ctx, "00:02:b3:00:00:01")
	if err != nil || byMAC.Link == nil {
		t.Errorf("GetDeviceByMAC link = %+v err=%v", byMAC.Link, err)
	}
	// Unlinked device has no Link.
	if byID[lan2.ID].Link != nil {
		t.Errorf("unlinked device has link: %+v", byID[lan2.ID].Link)
	}

	// Reassign tailnet to lan2: old link removed, new added.
	changes, err = st.ReplaceDeviceLinks(ctx, []DeviceLink{{
		LanDeviceID: lan2.ID, TailnetDeviceID: tn.ID,
		Source: scanner.LinkSourceAutoHostname, Confidence: scanner.LinkConfidenceWeak,
		Reason: "x",
	}}, 3000)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Removed) != 1 || len(changes.Added) != 1 {
		t.Fatalf("reassign changes = %+v", changes)
	}
	if got, err := st.GetActiveLinkForDevice(ctx, lan.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("lan still linked: %+v err=%v", got, err)
	}
	// Reason-only update keeps id and created_at.
	before, _ := st.GetActiveLinkForDevice(ctx, tn.ID)
	changes, err = st.ReplaceDeviceLinks(ctx, []DeviceLink{{
		LanDeviceID: lan2.ID, TailnetDeviceID: tn.ID,
		Source: scanner.LinkSourceAutoHostname, Confidence: scanner.LinkConfidenceStrong,
		Reason: "y",
	}}, 4000)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Updated) != 1 || len(changes.Added) != 0 || len(changes.Removed) != 0 {
		t.Fatalf("update changes = %+v", changes)
	}
	after, _ := st.GetActiveLinkForDevice(ctx, tn.ID)
	if after.ID != before.ID || after.CreatedAt != before.CreatedAt || after.UpdatedAt != 4000 || after.Reason != "y" {
		t.Errorf("after update = %+v (before %+v)", after, before)
	}

	// Empty desired removes everything.
	changes, _ = st.ReplaceDeviceLinks(ctx, nil, 5000)
	if len(changes.Removed) != 1 {
		t.Errorf("clear changes = %+v", changes)
	}
}

func TestDeviceLinksManualLinkReplacesConflict(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	lan, tn := seedLinkDevices(t, st)
	lan2, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:03", IP: "192.168.1.107", Hostname: "other"})
	// Auto link lan <-> tn, then manual link lan2 <-> tn replaces it.
	if _, err := st.ReplaceDeviceLinks(ctx, []DeviceLink{{
		LanDeviceID: lan.ID, TailnetDeviceID: tn.ID,
		Source: scanner.LinkSourceAutoHostname, Confidence: scanner.LinkConfidenceStrong, Reason: "auto",
	}}, 100); err != nil {
		t.Fatal(err)
	}
	link, changes, err := st.SetManualLink(ctx, lan2.ID, tn.ID, "用户手动关联", 200)
	if err != nil {
		t.Fatal(err)
	}
	if link.Source != scanner.LinkSourceManual || link.Confidence != scanner.LinkConfidenceStrong || link.Reason != "用户手动关联" {
		t.Errorf("manual link = %+v", link)
	}
	if len(changes.Removed) != 1 || changes.Removed[0].LanDeviceID != lan.ID || len(changes.Added) != 1 {
		t.Errorf("changes = %+v", changes)
	}
	// Repeating is a no-op returning the same row.
	same, changes2, err := st.SetManualLink(ctx, lan2.ID, tn.ID, "用户手动关联", 300)
	if err != nil || same.ID != link.ID || same.CreatedAt != 200 || !changes2.Empty() {
		t.Errorf("repeat = %+v changes=%+v err=%v", same, changes2, err)
	}
	// Unknown device -> ErrNotFound.
	if _, _, err := st.SetManualLink(ctx, 9999, tn.ID, "x", 400); !errors.Is(err, ErrNotFound) {
		t.Errorf("missing device err = %v", err)
	}
}

func TestDeviceLinksManualBlockAndAuto(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	lan, tn := seedLinkDevices(t, st)
	if _, err := st.ReplaceDeviceLinks(ctx, []DeviceLink{{
		LanDeviceID: lan.ID, TailnetDeviceID: tn.ID,
		Source: scanner.LinkSourceAutoCurAddr, Confidence: scanner.LinkConfidenceStrong, Reason: "auto",
	}}, 100); err != nil {
		t.Fatal(err)
	}
	block, changes, err := st.SetManualBlock(ctx, lan.ID, tn.ID, "", 200)
	if err != nil {
		t.Fatal(err)
	}
	if !block.ManualBlocked || block.Source != scanner.LinkSourceManual || block.Reason != "用户手动解除关联" {
		t.Errorf("block = %+v", block)
	}
	if len(changes.Removed) != 1 {
		t.Errorf("block changes = %+v", changes)
	}
	// Link view is gone, link_blocked flag set on both devices.
	d1, _ := st.GetDevice(ctx, lan.ID)
	d2, _ := st.GetDevice(ctx, tn.ID)
	if d1.Link != nil || d2.Link != nil || !d1.LinkBlocked || !d2.LinkBlocked {
		t.Errorf("after block: d1 link=%+v blocked=%v d2 link=%+v blocked=%v", d1.Link, d1.LinkBlocked, d2.Link, d2.LinkBlocked)
	}
	// ReplaceDeviceLinks must not re-add an active link on the blocked pair.
	changes, err = st.ReplaceDeviceLinks(ctx, []DeviceLink{{
		LanDeviceID: lan.ID, TailnetDeviceID: tn.ID,
		Source: scanner.LinkSourceAutoCurAddr, Confidence: scanner.LinkConfidenceStrong, Reason: "auto",
	}}, 300)
	if err != nil {
		t.Fatal(err)
	}
	if !changes.Empty() {
		t.Errorf("blocked pair re-linked: %+v", changes)
	}
	// Blocking a never-linked pair still records the block; repeat is a no-op.
	lan2, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:04", IP: "192.168.1.108", Hostname: "x"})
	b2, c2, err := st.SetManualBlock(ctx, lan2.ID, tn.ID, "", 400)
	if err != nil || !b2.ManualBlocked || len(c2.Removed) != 0 {
		t.Errorf("block unlinked pair = %+v changes=%+v err=%v", b2, c2, err)
	}
	_, c3, _ := st.SetManualBlock(ctx, lan2.ID, tn.ID, "", 500)
	if !c3.Empty() {
		t.Errorf("repeat block changes = %+v", c3)
	}
	// ListDeviceLinks returns both blocks.
	all, _ := st.ListDeviceLinks(ctx)
	if len(all) != 2 {
		t.Errorf("links = %+v, want 2 blocks", all)
	}
	active, _ := st.ListActiveDeviceLinks(ctx)
	if len(active) != 0 {
		t.Errorf("active links = %+v, want 0", active)
	}

	// Manual link on a blocked pair clears the block.
	link, changes, err := st.SetManualLink(ctx, lan.ID, tn.ID, "用户手动关联", 600)
	if err != nil || link.ManualBlocked || link.Source != scanner.LinkSourceManual {
		t.Fatalf("manual link over block = %+v err=%v", link, err)
	}
	if len(changes.Added) != 1 {
		t.Errorf("manual link changes = %+v", changes)
	}
	all, _ = st.ListDeviceLinks(ctx)
	if len(all) != 2 { // active manual link + block for lan2
		t.Errorf("links after manual = %+v", all)
	}

	// ClearManualOverrides(tn) removes both the manual link and remaining blocks.
	changes, err = st.ClearManualOverrides(ctx, 0, tn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes.Removed) != 1 {
		t.Errorf("clear changes = %+v", changes)
	}
	all, _ = st.ListDeviceLinks(ctx)
	if len(all) != 0 {
		t.Errorf("links after clear = %+v", all)
	}
	// ClearManualOverridesForPair only touches that pair.
	if _, _, err := st.SetManualBlock(ctx, lan.ID, tn.ID, "", 700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SetManualBlock(ctx, lan2.ID, tn.ID, "", 700); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ClearManualOverridesForPair(ctx, lan.ID, tn.ID); err != nil {
		t.Fatal(err)
	}
	all, _ = st.ListDeviceLinks(ctx)
	if len(all) != 1 || all[0].LanDeviceID != lan2.ID {
		t.Errorf("pair clear left %+v", all)
	}
	if _, err := st.ClearManualOverrides(ctx, 0, 0); err != nil {
		t.Errorf("zero clear err = %v", err)
	}
}

func TestDeviceLinkCascadeOnDelete(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	lan, tn := seedLinkDevices(t, st)
	if _, _, err := st.SetManualLink(ctx, lan.ID, tn.ID, "x", 100); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteDevice(ctx, tn.ID); err != nil {
		t.Fatal(err)
	}
	all, _ := st.ListDeviceLinks(ctx)
	if len(all) != 0 {
		t.Errorf("links after device delete = %+v, want none", all)
	}
}

func TestMigration0010UpgradesV9DBWithData(t *testing.T) {
	// Build a DB at v10 with devices, roll back the 0010 artifacts (drop
	// device_links + migration row, rebuild devices without cur_addr), reopen
	// and verify the in-place ALTER keeps everything and defaults cur_addr to ''.
	path := filepath.Join(t.TempDir(), "v9.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	lan, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:02:b3:00:00:01", IP: "192.168.1.115", Hostname: "dev-tm1604",
		Vendor: "Intel Corporate", Type: scanner.TypeComputer, Online: true, Services: []string{"tailscale"},
	})
	if err != nil {
		t.Fatal(err)
	}
	tn, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nDev1", IP: "100.64.0.107",
		Hostname: "dev-tm1604", TailnetDNSName: "dev-tm1604.ts.net", OS: "linux",
		Type: scanner.TypeComputer, Online: true, CurAddr: "192.168.1.115:41641",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.AddDeviceEventAt(ctx, lan.ID, "seen", "首次发现", "", 1000); err != nil {
		t.Fatal(err)
	}
	// Roll back to v9.
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE device_links`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE TABLE devices_v9 (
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
		http_server TEXT NOT NULL DEFAULT '', http_port INTEGER NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO devices_v9 SELECT id, mac, ip, hostname, name, note, vendor, type, online, is_gateway, services, first_seen, last_seen, created_at, updated_at, online_since, uptime_seconds, disconnects, type_source, network, tailnet_id, tailnet_dns_name, os, exit_node, tags, type_reason, open_ports, model, type_confidence, http_title, http_server, http_port FROM devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`ALTER TABLE devices_v9 RENAME TO devices`); err != nil {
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
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version IN (10, 12, 13)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v9 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 15 {
		t.Fatalf("schema version = %d, want 15", version)
	}
	gotLAN, err := st2.GetDevice(ctx, lan.ID)
	if err != nil || gotLAN.MAC != "00:02:b3:00:00:01" || gotLAN.Hostname != "dev-tm1604" || !gotLAN.Online {
		t.Errorf("lan device lost: %+v err=%v", gotLAN, err)
	}
	if gotLAN.CurAddr != "" || gotLAN.Link != nil {
		t.Errorf("lan after migrate cur_addr=%q link=%+v", gotLAN.CurAddr, gotLAN.Link)
	}
	gotTN, err := st2.GetDevice(ctx, tn.ID)
	if err != nil || gotTN.TailnetID != "nDev1" || gotTN.OS != "linux" {
		t.Errorf("tailnet device lost: %+v err=%v", gotTN, err)
	}
	if gotTN.CurAddr != "" {
		t.Errorf("pre-existing cur_addr should default empty after rollback+migrate: %q", gotTN.CurAddr)
	}
	var events int
	_ = st2.DB().QueryRow(`SELECT COUNT(*) FROM device_events WHERE device_id = ?`, lan.ID).Scan(&events)
	if events != 1 {
		t.Errorf("device_events = %d, want 1 (child rows intact)", events)
	}
	// New table is usable and enforces the one-to-one partial unique indexes.
	if _, _, err := st2.SetManualLink(ctx, lan.ID, tn.ID, "升级后手动关联", 100); err != nil {
		t.Fatalf("manual link after upgrade: %v", err)
	}
	if _, err := st2.DB().Exec(`INSERT INTO device_links (lan_device_id, tailnet_device_id, source, confidence, reason, manual_blocked, created_at, updated_at) VALUES (?, ?, 'auto_hostname', 'strong', '', 0, 1, 1)`, lan.ID, tn.ID); err == nil {
		t.Errorf("duplicate active link for the same pair was accepted")
	}
	if _, err := st2.DB().Exec(`INSERT INTO device_links (lan_device_id, tailnet_device_id, source, confidence, reason, manual_blocked, created_at, updated_at) VALUES (?, ?, 'auto_hostname', 'strong', '', 0, 1, 1)`, lan.ID, 2147483647); err == nil {
		t.Errorf("link with a non-existent tailnet device was accepted")
	}
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	// Reopen: idempotent, link persisted, single migration row.
	st3, err := Open(path)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer st3.Close()
	var n int
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 10`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 10 rows = %d err=%v", n, err)
	}
	link, err := st3.GetActiveLinkForDevice(ctx, tn.ID)
	if err != nil || link.Source != scanner.LinkSourceManual || link.LanDeviceID != lan.ID {
		t.Errorf("persisted link = %+v err=%v", link, err)
	}
}
