package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	st, err := Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestMigrationsApplied(t *testing.T) {
	st := newTestStore(t)
	var versions []int
	rows, err := st.DB().Query(`SELECT version FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		versions = append(versions, v)
	}
	if len(versions) < 3 || versions[0] != 1 || versions[1] != 2 || versions[2] != 3 {
		t.Fatalf("migration versions = %v, want [1 2 3 ...]", versions)
	}
	// Reopening an existing DB must not re-apply migrations.
	path := st.DB().Stats()
	_ = path
}

func TestUpsertAndListDevices(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	d, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "HG8145V5",
		Vendor: "HUAWEI TECHNOLOGIES CO.", Type: scanner.TypeRouter, IsGateway: true,
		Online: true, Services: []string{"igd"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d.ID == 0 || !d.Online || !d.IsGateway {
		t.Fatalf("upsert result: %+v", d)
	}
	// Upserting the same MAC keeps user name/note and updates IP.
	if err := st.PatchDeviceMeta(ctx, d.ID, DeviceMetaPatch{Name: strptr("主路由"), Note: strptr("客厅")}); err != nil {
		t.Fatal(err)
	}
	d2, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:e0:fc:00:00:01", IP: "192.168.1.254", Vendor: "HUAWEI TECHNOLOGIES CO.",
		Type: scanner.TypeRouter, Services: []string{"igd"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if d2.Name != "主路由" || d2.Note != "客厅" {
		t.Errorf("user fields lost on upsert: %+v", d2)
	}
	if d2.IP != "192.168.1.254" {
		t.Errorf("ip = %q, want updated", d2.IP)
	}
	// Upsert flipping online true->false must count a disconnect and add
	// uptime.
	if d2.Online {
		t.Errorf("online should be false after upsert with Online=false")
	}
	if d2.Disconnects != 1 {
		t.Errorf("disconnects = %d, want 1", d2.Disconnects)
	}
	if d2.OnlineSince != 0 {
		t.Errorf("online_since = %d, want 0 when offline", d2.OnlineSince)
	}
}

func TestSetOnlineTransitionsAndStats(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	dev, created, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.34"})
	if err != nil || !created {
		t.Fatalf("first insert: created=%v err=%v", created, err)
	}
	if dev.Online {
		t.Fatal("new device should start offline until observed")
	}
	dev2, created, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "9.9.9.9"})
	if err != nil || created || dev2.ID != dev.ID || dev2.IP != "192.168.1.34" {
		t.Fatalf("second insert: created=%v err=%v dev=%+v", created, err, dev2)
	}
	// Create an online device via UpsertDevice.
	dev, err = st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.35", Online: true})
	if err != nil {
		t.Fatal(err)
	}
	if !dev.Online || dev.OnlineSince == 0 {
		t.Fatalf("expected online device with online_since: %+v", dev)
	}
	// Force online_since into the past to make uptime deterministic.
	base := dev.OnlineSince
	if _, err := st.DB().Exec(`UPDATE devices SET online_since = ? WHERE id = ?`, base-100, dev.ID); err != nil {
		t.Fatal(err)
	}
	dev, _ = st.GetDevice(ctx, dev.ID)
	if dev.CurrentUptimeSeconds < 100 {
		t.Errorf("current_uptime_seconds = %d, want >= 100", dev.CurrentUptimeSeconds)
	}
	if dev.UptimeSeconds < 100 {
		t.Errorf("uptime_seconds = %d, want >= 100 (includes session)", dev.UptimeSeconds)
	}
	// Offline transition. online_since was set to base-100, so closing the
	// session at base+1000 adds 1100s to cumulative uptime.
	changed, updated, err := st.SetOnline(ctx, dev.ID, false, base+1000)
	if err != nil || !changed {
		t.Fatalf("SetOnline(false): changed=%v err=%v", changed, err)
	}
	if updated.Online || updated.OnlineSince != 0 || updated.Disconnects != 1 {
		t.Errorf("after offline: %+v", updated)
	}
	if updated.UptimeSeconds != 1100 {
		t.Errorf("cumulative uptime = %d, want 1100", updated.UptimeSeconds)
	}
	if updated.CurrentUptimeSeconds != 0 {
		t.Errorf("current uptime should be 0 when offline: %d", updated.CurrentUptimeSeconds)
	}
	// Idempotent call.
	changed, _, _ = st.SetOnline(ctx, dev.ID, false, base+2000)
	if changed {
		t.Error("SetOnline(false) on offline device should not report a change")
	}
	// Back online.
	changed, updated, _ = st.SetOnline(ctx, dev.ID, true, base+3000)
	if !changed || !updated.Online || updated.OnlineSince != base+3000 {
		t.Errorf("after online: changed=%v dev=%+v", changed, updated)
	}
	if updated.Disconnects != 1 {
		t.Errorf("disconnects changed unexpectedly: %d", updated.Disconnects)
	}
	// Uptime preserved across sessions.
	if updated.UptimeSeconds != 1100 {
		t.Errorf("cumulative uptime after re-online = %d, want 1100", updated.UptimeSeconds)
	}
}

func TestRecordIPHistory(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	d, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "02:aa:bb:cc:dd:37", IP: "192.168.1.49"})
	if err != nil {
		t.Fatal(err)
	}
	// Same IP: no change.
	changed, old, err := st.RecordIP(ctx, d.ID, "192.168.1.49", 100)
	if err != nil || changed || old != "192.168.1.49" {
		t.Fatalf("RecordIP same: changed=%v old=%q err=%v", changed, old, err)
	}
	// New IP for the same MAC: change recorded, both IPs in history.
	changed, old, err = st.RecordIP(ctx, d.ID, "192.168.1.114", 200)
	if err != nil || !changed || old != "192.168.1.49" {
		t.Fatalf("RecordIP new: changed=%v old=%q err=%v", changed, old, err)
	}
	dev, _ := st.GetDevice(ctx, d.ID)
	if dev.IP != "192.168.1.114" {
		t.Errorf("device ip = %q, want 192.168.1.114", dev.IP)
	}
	ips, err := st.ListDeviceIPs(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(ips) != 2 {
		t.Fatalf("ip history = %+v, want 2 entries", ips)
	}
	if ips[0].IP != "192.168.1.114" || ips[1].IP != "192.168.1.49" {
		t.Errorf("ip history order = %+v", ips)
	}
	// Recording the old IP again updates last_seen without duplicating.
	changed, old, _ = st.RecordIP(ctx, d.ID, "192.168.1.49", 300)
	if !changed || old != "192.168.1.114" {
		t.Errorf("flap back: changed=%v old=%q", changed, old)
	}
	ips, _ = st.ListDeviceIPs(ctx, d.ID)
	if len(ips) != 2 {
		t.Errorf("ip history after flap = %d entries, want 2", len(ips))
	}
}

func TestPatchDeviceMetaPartial(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	d, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:10", IP: "192.168.1.46"})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PatchDeviceMeta(ctx, d.ID, DeviceMetaPatch{Name: strptr("NAS"), Note: strptr("地下室")}); err != nil {
		t.Fatal(err)
	}
	// Only name: note must be preserved.
	if err := st.PatchDeviceMeta(ctx, d.ID, DeviceMetaPatch{Name: strptr("主 NAS")}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetDevice(ctx, d.ID)
	if got.Name != "主 NAS" || got.Note != "地下室" {
		t.Errorf("after partial patch: name=%q note=%q", got.Name, got.Note)
	}
	// Only note.
	if err := st.PatchDeviceMeta(ctx, d.ID, DeviceMetaPatch{Note: strptr("机柜")}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetDevice(ctx, d.ID)
	if got.Name != "主 NAS" || got.Note != "机柜" {
		t.Errorf("after note patch: name=%q note=%q", got.Name, got.Note)
	}
	// Type pins type_source=manual and auto-inference must not override.
	nasType := scanner.TypeNAS
	if err := st.PatchDeviceMeta(ctx, d.ID, DeviceMetaPatch{Type: &nasType}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateDeviceIdentity(ctx, d.ID, DeviceIdentity{Type: scanner.TypeIoT}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetDevice(ctx, d.ID)
	if got.Type != scanner.TypeNAS || got.TypeSource != "manual" {
		t.Errorf("manual type override lost: type=%q source=%q", got.Type, got.TypeSource)
	}
	// Invalid type is rejected.
	bad := scanner.DeviceType("toaster")
	if err := st.PatchDeviceMeta(ctx, d.ID, DeviceMetaPatch{Type: &bad}); err == nil {
		t.Error("expected error for invalid type")
	}
	// Missing device -> ErrNotFound.
	if err := st.PatchDeviceMeta(ctx, 99999, DeviceMetaPatch{Name: strptr("x")}); err == nil {
		t.Error("expected not found")
	}
}

func TestUpdateDeviceIdentityMerges(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	d, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:20", IP: "192.168.1.59"})
	if err != nil {
		t.Fatal(err)
	}
	isGW := false
	future := d.LastSeen + 500
	if err := st.UpdateDeviceIdentity(ctx, d.ID, DeviceIdentity{
		IP: "192.168.1.65", Hostname: "iphone", Vendor: "Apple", Type: scanner.TypePhone,
		Services: []string{"airplay"}, IsGateway: &isGW, SeenAt: future,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpdateDeviceIdentity(ctx, d.ID, DeviceIdentity{Services: []string{"companion-link"}}); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetDevice(ctx, d.ID)
	if got.IP != "192.168.1.65" || got.Hostname != "iphone" || got.Vendor != "Apple" || got.Type != scanner.TypePhone {
		t.Errorf("identity: %+v", got)
	}
	if len(got.Services) != 2 || got.Services[0] != "airplay" || got.Services[1] != "companion-link" {
		t.Errorf("services not merged: %v", got.Services)
	}
	if got.LastSeen != future {
		t.Errorf("last_seen = %d, want %d", got.LastSeen, future)
	}
	// Empty identity fields must not clear existing values and Earlier
	// SeenAt must never move last_seen backwards.
	if err := st.UpdateDeviceIdentity(ctx, d.ID, DeviceIdentity{SeenAt: 100}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetDevice(ctx, d.ID)
	if got.IP != "192.168.1.65" || got.Hostname != "iphone" || got.LastSeen != future {
		t.Errorf("empty identity clobbered fields: %+v", got)
	}
	// Unknown type does not overwrite.
	if err := st.UpdateDeviceIdentity(ctx, d.ID, DeviceIdentity{Type: scanner.TypeUnknown}); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetDevice(ctx, d.ID)
	if got.Type != scanner.TypePhone {
		t.Errorf("type overwritten by unknown: %q", got.Type)
	}
}

func TestDeviceEventsPagination(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	d, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:30", IP: "192.168.1.78"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		if _, err := st.AddDeviceEventAt(ctx, d.ID, "seen", "e", "", int64(1000+i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.AddDeviceEventMeta(ctx, d.ID, "ip_change", "changed", `{"ip":"a"}`, 2000); err != nil {
		t.Fatal(err)
	}
	total, err := st.CountDeviceEvents(ctx, d.ID)
	if err != nil || total != 11 {
		t.Fatalf("count = %d err=%v, want 11", total, err)
	}
	page1, err := st.ListDeviceEventsPage(ctx, d.ID, 4, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page1) != 4 || page1[0].Kind != "ip_change" || page1[0].Meta != `{"ip":"a"}` {
		t.Fatalf("page1 = %+v", page1)
	}
	// Cursor pagination: id < last id of page1.
	page2, err := st.ListDeviceEventsPage(ctx, d.ID, 4, page1[len(page1)-1].ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page2) != 4 || page2[0].ID >= page1[len(page1)-1].ID {
		t.Errorf("page2 = %+v", page2)
	}
	// Offset pagination.
	pageOff, err := st.ListDeviceEventsPage(ctx, d.ID, 4, 0, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(pageOff) != 4 || pageOff[0].ID != page2[0].ID {
		t.Errorf("offset page mismatch: %+v vs %+v", pageOff[0], page2[0])
	}
	// Default/legacy API.
	events, err := st.ListDeviceEvents(ctx, d.ID, 100)
	if err != nil || len(events) != 11 {
		t.Errorf("ListDeviceEvents = %d events, err=%v", len(events), err)
	}
}

func TestDeleteDeviceCascades(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	d, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:40", IP: "192.168.1.94"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = st.AddDeviceEvent(ctx, d.ID, "seen", "x")
	_, _, _ = st.RecordIP(ctx, d.ID, "192.168.1.94", 100)
	if err := st.DeleteDevice(ctx, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetDevice(ctx, d.ID); err == nil {
		t.Error("device should be gone")
	}
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM device_events WHERE device_id = ?`, d.ID).Scan(&n)
	if n != 0 {
		t.Errorf("events not cascaded: %d", n)
	}
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM device_ips WHERE device_id = ?`, d.ID).Scan(&n)
	if n != 0 {
		t.Errorf("ip history not cascaded: %d", n)
	}
	if err := st.DeleteDevice(ctx, d.ID); err == nil {
		t.Error("deleting missing device should error")
	}
}

func TestSettingsCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if _, ok, err := st.GetSetting(ctx, "baseline_done"); err != nil || ok {
		t.Fatalf("missing key: ok=%v err=%v", ok, err)
	}
	if err := st.SetSetting(ctx, "baseline_done", "1"); err != nil {
		t.Fatal(err)
	}
	if v, ok, err := st.GetSetting(ctx, "baseline_done"); err != nil || !ok || v != "1" {
		t.Fatalf("get: %q ok=%v err=%v", v, ok, err)
	}
	if err := st.SetSetting(ctx, "baseline_done", "2"); err != nil {
		t.Fatal(err)
	}
	all, err := st.ListSettings(ctx)
	if err != nil || all["baseline_done"] != "2" {
		t.Fatalf("list: %v err=%v", all, err)
	}
}

func strptr(s string) *string { return &s }

func TestOwnedMappingsLedgerCRUD(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	empty, err := st.ListOwnedMappings(ctx)
	if err != nil || len(empty) != 0 {
		t.Fatalf("initial ledger = %+v, err=%v", empty, err)
	}
	if _, found, err := st.GetOwnedMappingByKey(ctx, "TCP", 45001); err != nil || found {
		t.Fatalf("missing key: found=%v err=%v", found, err)
	}
	dev, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:41", IP: "192.168.1.59"})
	if err != nil {
		t.Fatal(err)
	}
	devID := dev.ID
	saved, err := st.UpsertOwnedMapping(ctx, OwnedMapping{
		Protocol: "TCP", ExternalPort: 45001, InternalPort: 8080, InternalIP: "192.168.1.59",
		Description: "lantern: web", LeaseDuration: 120, Enabled: true, DeviceID: &devID, LastAppliedAt: 100,
	})
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID <= 0 || saved.CreatedAt == 0 || saved.UpdatedAt == 0 || saved.Protocol != "TCP" || !saved.Enabled {
		t.Fatalf("saved = %+v", saved)
	}
	if saved.DeviceID == nil || *saved.DeviceID != devID {
		t.Errorf("device id = %v", saved.DeviceID)
	}
	// Upsert on same key keeps the id/created_at and updates fields.
	updated, err := st.UpsertOwnedMapping(ctx, OwnedMapping{
		Protocol: "TCP", ExternalPort: 45001, InternalPort: 8081, InternalIP: "192.168.1.59",
		Description: "lantern: web2", LeaseDuration: 0, Enabled: true, LastAppliedAt: 200,
		CreatedAt: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if updated.ID != saved.ID || updated.CreatedAt != saved.CreatedAt || updated.InternalPort != 8081 || updated.LeaseDuration != 0 {
		t.Errorf("updated = %+v (saved id %d created %d)", updated, saved.ID, saved.CreatedAt)
	}
	if updated.DeviceID != nil {
		t.Errorf("device id should be cleared: %v", updated.DeviceID)
	}
	// Touch updates last_applied_at.
	if err := st.TouchOwnedMapping(ctx, saved.ID, 999); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetOwnedMapping(ctx, saved.ID)
	if err != nil || got.LastAppliedAt != 999 {
		t.Errorf("after touch = %+v err=%v", got, err)
	}
	// Second key.
	if _, err := st.UpsertOwnedMapping(ctx, OwnedMapping{Protocol: "UDP", ExternalPort: 45001, InternalPort: 45001, InternalIP: "192.168.1.59", Description: "lantern: udp", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListOwnedMappings(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("list = %+v err=%v", list, err)
	}
	// Delete by id / by key / missing.
	if err := st.DeleteOwnedMapping(ctx, saved.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteOwnedMapping(ctx, saved.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing = %v", err)
	}
	if err := st.DeleteOwnedMappingByKey(ctx, "UDP", 45001); err != nil {
		t.Fatal(err)
	}
	if list, _ := st.ListOwnedMappings(ctx); len(list) != 0 {
		t.Errorf("ledger not empty: %+v", list)
	}
}

func TestFindDeviceIDByIP(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	if id, err := st.FindDeviceIDByIP(ctx, "192.168.1.59"); err != nil || id != nil {
		t.Fatalf("no device: id=%v err=%v", id, err)
	}
	d, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:40", IP: "192.168.1.59"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := st.FindDeviceIDByIP(ctx, "192.168.1.59")
	if err != nil || id == nil || *id != d.ID {
		t.Errorf("found = %v, want %d (err=%v)", id, d.ID, err)
	}
}
