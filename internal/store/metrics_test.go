package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

func TestMetricsStoreHealthTargetsAndSamples(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	gw, err := st.UpsertDevice(ctx, scanner.Device{MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	pc, err := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.16", Type: scanner.TypeComputer, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := st.ReplaceHealthTargets(ctx, []int64{gw.ID, pc.ID}, 1000); err != nil || n != 2 {
		t.Fatalf("replace: n=%d err=%v", n, err)
	}
	// Missing device ids are skipped.
	if n, err := st.ReplaceHealthTargets(ctx, []int64{gw.ID, pc.ID, 9999}, 1001); err != nil || n != 2 {
		t.Fatalf("replace with missing: n=%d err=%v", n, err)
	}
	rows, err := st.ListHealthTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].DeviceID != gw.ID || !rows[0].IsGateway || rows[1].DeviceID != pc.ID || rows[1].CreatedAt != 1000 {
		t.Fatalf("targets = %+v", rows)
	}
	// Device IP change is synced into health_targets.ip.
	if _, _, err := st.RecordIP(ctx, pc.ID, "192.168.1.66", 2000); err != nil {
		t.Fatal(err)
	}
	n, err := st.SyncHealthTargetIPs(ctx)
	if err != nil || n != 1 {
		t.Fatalf("sync ips: n=%d err=%v", n, err)
	}
	rows, _ = st.ListHealthTargets(ctx)
	if rows[1].IP != "192.168.1.66" || rows[1].DeviceIP != "192.168.1.66" {
		t.Errorf("target ip after sync = %+v", rows[1])
	}
	// Deleting the device cascades the target row.
	if err := st.DeleteDevice(ctx, pc.ID); err != nil {
		t.Fatal(err)
	}
	if c, _ := st.CountHealthTargets(ctx); c != 1 {
		t.Errorf("targets after delete = %d, want 1", c)
	}
	if n, err := st.ReplaceHealthTargets(ctx, []int64{gw.ID}, 3000); err != nil || n != 1 {
		t.Fatalf("shrink: n=%d err=%v", n, err)
	}

	// Samples: insert with/without RTTs, query both ways and latest.
	avg, minV, maxV, jit := 1.5, 1.0, 2.0, 0.25
	devID := gw.ID
	if err := st.InsertHealthSample(ctx, HealthSample{TargetIP: "192.168.1.1", DeviceID: &devID, TS: 100, Sent: 3, Lost: 0,
		RTTMinMS: &minV, RTTAvgMS: &avg, RTTMaxMS: &maxV, JitterMS: &jit, Source: "icmp"}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertHealthSample(ctx, HealthSample{TargetIP: "192.168.1.1", DeviceID: &devID, TS: 160, Sent: 3, Lost: 3, Source: "icmp"}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertHealthSample(ctx, HealthSample{TargetIP: "192.168.1.1", DeviceID: &devID, TS: 220, Sent: 1, Lost: 0, RTTAvgMS: &avg, Source: "tcp"}); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListHealthSamples(ctx, "192.168.1.1", 100, 160)
	if err != nil || len(list) != 2 {
		t.Fatalf("samples [100,160] = %d err=%v", len(list), err)
	}
	if list[0].RTTAvgMS == nil || *list[0].RTTAvgMS != 1.5 || list[0].LossPct != 0 || list[1].LossPct != 100 || list[1].RTTAvgMS != nil {
		t.Errorf("samples = %+v", list)
	}
	byDev, err := st.ListHealthSamplesByDevice(ctx, gw.ID, 0, 1000)
	if err != nil || len(byDev) != 3 {
		t.Fatalf("by device = %d err=%v", len(byDev), err)
	}
	latest, ok, err := st.LatestHealthSample(ctx, "192.168.1.1")
	if err != nil || !ok || latest.TS != 220 || latest.Source != "tcp" {
		t.Errorf("latest = %+v ok=%v err=%v", latest, ok, err)
	}
	at, ok, err := st.LatestHealthSampleAtOrBefore(ctx, "192.168.1.1", 150)
	if err != nil || !ok || at.TS != 100 {
		t.Errorf("at or before = %+v ok=%v err=%v", at, ok, err)
	}
	if _, ok, _ := st.LatestHealthSample(ctx, "10.9.9.9"); ok {
		t.Error("latest for unknown ip should be false")
	}
	// Purge older than 160 removes one row.
	if n, err := st.PurgeHealthSamplesBefore(ctx, 160); err != nil || n != 1 {
		t.Errorf("purge n=%d err=%v", n, err)
	}
}

func TestMetricsStoreDNSSpeedIPv6(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	// DNS samples.
	_ = st.InsertDNSSample(ctx, DNSSample{TS: 100, Domain: "b.example", Resolver: "system", OK: true, DurationMS: 12.5, IPs: []string{"1.2.3.4"}})
	_ = st.InsertDNSSample(ctx, DNSSample{TS: 200, Domain: "a.example", Resolver: "192.168.1.1", OK: false, DurationMS: 3000, Error: "timeout"})
	_ = st.InsertDNSSample(ctx, DNSSample{TS: 300, Domain: "a.example", Resolver: "192.168.1.1", OK: true, DurationMS: 20, IPs: []string{"5.6.7.8"}})
	list, err := st.ListDNSSamples(ctx, 0, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Domain != "a.example" || list[0].TS != 200 || list[1].TS != 300 || list[2].Domain != "b.example" {
		t.Fatalf("dns samples = %+v", list)
	}
	if list[0].OK || list[0].Error != "timeout" || !list[1].OK || len(list[1].IPs) != 1 || list[1].IPs[0] != "5.6.7.8" {
		t.Errorf("dns sample fields = %+v", list[:2])
	}
	latest, ok, err := st.LatestDNSSample(ctx)
	if err != nil || !ok || latest.TS != 300 || latest.Domain != "a.example" {
		t.Errorf("latest dns = %+v ok=%v err=%v", latest, ok, err)
	}
	if n, _ := st.PurgeDNSSamplesBefore(ctx, 250); n != 2 {
		t.Errorf("purge dns = %d, want 2", n)
	}

	// Speed samples.
	_ = st.InsertSpeedSample(ctx, SpeedSample{TS: 100, URL: "http://u/1", Bytes: 5000000, DurationMS: 500, TTFBMS: 20, Mbps: 80, OK: true})
	_ = st.InsertSpeedSample(ctx, SpeedSample{TS: 200, URL: "http://u/2", Bytes: 0, DurationMS: 100, TTFBMS: 0, Mbps: 0, OK: false, Error: "HTTP 404"})
	sp, err := st.ListSpeedSamples(ctx, 0, 1000)
	if err != nil || len(sp) != 2 || sp[0].Mbps != 80 || sp[1].OK || sp[1].Error != "HTTP 404" {
		t.Errorf("speed samples = %+v err=%v", sp, err)
	}
	lat, ok, err := st.LatestSpeedSample(ctx)
	if err != nil || !ok || lat.TS != 200 || lat.URL != "http://u/2" || lat.OK {
		t.Errorf("latest speed = %+v ok=%v err=%v", lat, ok, err)
	}
	if n, _ := st.PurgeSpeedSamplesBefore(ctx, 150); n != 1 {
		t.Errorf("purge speed = %d, want 1", n)
	}

	// IPv6 snapshots.
	if err := st.InsertIPv6Snapshot(ctx, 100, `{"available":true}`); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertIPv6Snapshot(ctx, 200, `{"available":false}`); err != nil {
		t.Fatal(err)
	}
	ts, doc, ok, err := st.LatestIPv6Snapshot(ctx)
	if err != nil || !ok || ts != 200 || doc != `{"available":false}` {
		t.Errorf("latest ipv6 = ts %d doc %q ok=%v err=%v", ts, doc, ok, err)
	}
	if n, _ := st.PurgeIPv6SnapshotsBefore(ctx, 999); n != 1 {
		t.Errorf("purge ipv6 = %d, want 1", n)
	}
	if ts, _, ok, _ := st.LatestIPv6Snapshot(ctx); !ok || ts != 200 {
		t.Errorf("newest snapshot must survive purge: ts=%d ok=%v", ts, ok)
	}

	// Notification kind validation includes health.
	if !NotificationKindValid("health") || !NotificationKindValid("new_device") || NotificationKindValid("bogus") {
		t.Errorf("NotificationKindValid mismatch")
	}
	// The notification table accepts kind=health.
	if _, err := st.CreateNotification(ctx, Notification{Kind: "health", Title: "网关无法连通"}); err != nil {
		t.Fatalf("create health notification: %v", err)
	}
}

func TestMigration0006UpgradesV5DBWithData(t *testing.T) {
	// Build a database at schema version 5 (the current x99 production
	// version), add real rows, then drop the 0006 artifacts and reopen to
	// verify the in-place upgrade keeps devices/targets/samples intact.
	path := filepath.Join(t.TempDir(), "v5.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	gw, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "HG8145V5", Type: scanner.TypeRouter,
		Online: true, IsGateway: true, Services: []string{"igd"}, Model: "EchoLife", OpenPorts: []int{80, 443},
		TypeReason: "默认网关（路由器）", TypeConfidence: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PatchDeviceMeta(ctx, gw.ID, DeviceMetaPatch{Name: strptr("主路由"), Note: strptr("弱电箱")}); err != nil {
		t.Fatal(err)
	}
	pc, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "00:fa:00:00:00:03", IP: "192.168.1.18", Hostname: "desktop", Type: scanner.TypeComputer,
		Online: true, OpenPorts: []int{22, 80, 3389}, HTTPTitle: "Old Title", HTTPServer: "Microsoft-IIS/10.0", HTTPPort: 80,
	})
	if err != nil {
		t.Fatal(err)
	}
	avg := 1.5
	devID := gw.ID
	if err := st.InsertHealthSample(ctx, HealthSample{TargetIP: "192.168.1.1", DeviceID: &devID, TS: time.Now().Unix(), Sent: 3, Lost: 0, RTTAvgMS: &avg, Source: "icmp"}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Roll the database back to schema 0005: drop the 0006 tables and device
	// columns by rebuilding devices with the exact 0005 column list.
	st, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`CREATE TABLE devices_v5 (
		id INTEGER PRIMARY KEY AUTOINCREMENT, mac TEXT NOT NULL DEFAULT '', ip TEXT NOT NULL DEFAULT '',
		hostname TEXT NOT NULL DEFAULT '', name TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '',
		vendor TEXT NOT NULL DEFAULT '', type TEXT NOT NULL DEFAULT 'unknown', online INTEGER NOT NULL DEFAULT 0,
		is_gateway INTEGER NOT NULL DEFAULT 0, services TEXT NOT NULL DEFAULT '[]', first_seen INTEGER NOT NULL DEFAULT 0,
		last_seen INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL DEFAULT 0, updated_at INTEGER NOT NULL DEFAULT 0,
		online_since INTEGER NOT NULL DEFAULT 0, uptime_seconds INTEGER NOT NULL DEFAULT 0, disconnects INTEGER NOT NULL DEFAULT 0,
		type_source TEXT NOT NULL DEFAULT '', network TEXT NOT NULL DEFAULT 'lan', tailnet_id TEXT NOT NULL DEFAULT '',
		tailnet_dns_name TEXT NOT NULL DEFAULT '', os TEXT NOT NULL DEFAULT '', exit_node INTEGER NOT NULL DEFAULT 0,
		tags TEXT NOT NULL DEFAULT '[]', type_reason TEXT NOT NULL DEFAULT '', open_ports TEXT NOT NULL DEFAULT '[]',
		model TEXT NOT NULL DEFAULT '', type_confidence REAL NOT NULL DEFAULT 0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`INSERT INTO devices_v5 SELECT id, mac, ip, hostname, name, note, vendor, type, online, is_gateway, services, first_seen, last_seen, created_at, updated_at, online_since, uptime_seconds, disconnects, type_source, network, tailnet_id, tailnet_dns_name, os, exit_node, tags, type_reason, open_ports, model, type_confidence FROM devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DROP TABLE devices`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`ALTER TABLE devices_v5 RENAME TO devices`); err != nil {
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
	for _, tbl := range []string{"health_targets", "health_samples", "dns_samples", "speed_samples", "ipv6_snapshots"} {
		if _, err := st.DB().Exec(`DROP TABLE ` + tbl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version IN (6, 10, 12, 13, 14)`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: only 0006 runs.
	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v5 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 14 {
		t.Fatalf("schema version = %d, want 14", version)
	}
	gotGW, err := st2.GetDevice(ctx, gw.ID)
	if err != nil {
		t.Fatalf("get gateway: %v", err)
	}
	if gotGW.Name != "主路由" || gotGW.Note != "弱电箱" || !gotGW.IsGateway || !gotGW.Online ||
		gotGW.Model != "EchoLife" || gotGW.TypeReason != "默认网关（路由器）" || len(gotGW.OpenPorts) != 2 {
		t.Errorf("gateway fields lost: %+v", gotGW)
	}
	// 0006 columns exist with empty defaults on pre-existing rows.
	if gotGW.HTTPTitle != "" || gotGW.HTTPServer != "" || gotGW.HTTPPort != 0 {
		t.Errorf("0006 defaults on old row: %+v", gotGW)
	}
	gotPC, err := st2.GetDevice(ctx, pc.ID)
	if err != nil {
		t.Fatalf("get pc: %v", err)
	}
	// The simulated v5 rollback drops the 0006 columns, so the upgraded row
	// has empty HTTP fingerprints; other data must survive.
	if gotPC.HTTPTitle != "" || gotPC.HTTPServer != "" || gotPC.HTTPPort != 0 {
		t.Errorf("0006 defaults on upgraded pc row: %+v", gotPC)
	}
	if gotPC.MAC != "00:fa:00:00:00:03" || len(gotPC.OpenPorts) != 3 || !gotPC.Online {
		t.Errorf("pc fields lost in upgrade: %+v", gotPC)
	}
	// New HTTP fingerprint fields are writable after upgrade.
	if err := st2.UpdateDeviceIdentity(ctx, pc.ID, DeviceIdentity{HTTPTitle: "Everything", HTTPServer: "nginx", HTTPPort: 8080}); err != nil {
		t.Fatal(err)
	}
	gotPC, _ = st2.GetDevice(ctx, pc.ID)
	if gotPC.HTTPTitle != "Everything" || gotPC.HTTPServer != "nginx" || gotPC.HTTPPort != 8080 {
		t.Errorf("0006 fields not writable: %+v", gotPC)
	}
	// New tables work.
	if _, err := st2.ReplaceHealthTargets(ctx, []int64{gw.ID, pc.ID}, 1); err != nil {
		t.Fatalf("targets after upgrade: %v", err)
	}
	if err := st2.InsertDNSSample(ctx, DNSSample{TS: 1, Domain: "x", OK: true, DurationMS: 1}); err != nil {
		t.Fatal(err)
	}
	if err := st2.InsertSpeedSample(ctx, SpeedSample{TS: 1, OK: true, Mbps: 10}); err != nil {
		t.Fatal(err)
	}
	if err := st2.InsertIPv6Snapshot(ctx, 1, `{}`); err != nil {
		t.Fatal(err)
	}
	// Child rows and FK integrity remain intact.
	if rows, err := st2.DB().Query(`PRAGMA foreign_key_check`); err == nil {
		if rows.Next() {
			t.Error("foreign_key_check violation after 0006")
		}
		rows.Close()
	}
	// Cascade delete still works for health_targets.
	if err := st2.DeleteDevice(ctx, pc.ID); err != nil {
		t.Fatal(err)
	}
	if c, _ := st2.CountHealthTargets(ctx); c != 1 {
		t.Errorf("targets after delete = %d, want 1", c)
	}
	// Reopen again: idempotent.
	if err := st2.Close(); err != nil {
		t.Fatal(err)
	}
	st3, err := Open(path)
	if err != nil {
		t.Fatalf("second reopen: %v", err)
	}
	defer st3.Close()
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 6`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("migration 6 rows = %d err=%v", version, err)
	}
}
