package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func TestMigration0007UpgradesV6DBWithData(t *testing.T) {
	// Build a database at schema version 6 (the Phase 2 production version),
	// add real rows, drop the 0007 artifacts and reopen to verify the in-place
	// upgrade keeps devices/notifications and creates usable 0007 tables.
	path := filepath.Join(t.TempDir(), "v6.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dev, err := st.UpsertDevice(ctx, scanner.Device{MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "HGW", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateNotification(ctx, Notification{Kind: "new_device", Title: "发现新设备", Body: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.InsertSecurityEvent(ctx, SecurityEvent{TS: 100, Kind: "multi_ip", Severity: "info", IP: "192.168.1.45"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateWebhook(ctx, Webhook{Name: "h", URL: "http://192.168.1.18:8123/x", Events: []string{"*"}, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// Roll back to v6: drop 0007 tables and the migration row.
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = OFF`); err != nil {
		t.Fatal(err)
	}
	for _, tbl := range []string{"webhook_deliveries", "webhooks", "security_events"} {
		if _, err := st.DB().Exec(`DROP TABLE ` + tbl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.DB().Exec(`PRAGMA foreign_keys = ON`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB().Exec(`DELETE FROM schema_migrations WHERE version = 7`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen v6 db: %v", err)
	}
	defer st2.Close()
	var version int
	if err := st2.DB().QueryRow(`SELECT MAX(version) FROM schema_migrations`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != 12 {
		t.Fatalf("schema version = %d, want 12", version)
	}
	// Existing data survived.
	got, err := st2.GetDevice(ctx, dev.ID)
	if err != nil || got.MAC != "00:e0:fc:00:00:01" || !got.IsGateway {
		t.Errorf("device lost: %+v err=%v", got, err)
	}
	notifs, _, _ := st2.ListNotifications(ctx, 10)
	if len(notifs) != 1 || notifs[0].Kind != "new_device" {
		t.Errorf("notifications lost: %+v", notifs)
	}
	// New tables are usable after upgrade.
	ev, err := st2.InsertSecurityEvent(ctx, SecurityEvent{TS: 200, Kind: "ip_conflict", Severity: "medium", IP: "192.168.1.89", MAC: "aa:bb:cc:dd:ee:37", Detail: "d", Meta: `{"ip":"192.168.1.89"}`})
	if err != nil || ev.ID == 0 {
		t.Fatalf("insert security event: %+v err=%v", ev, err)
	}
	if err := st2.AckSecurityEvent(ctx, ev.ID, 300); err != nil {
		t.Fatalf("ack: %v", err)
	}
	evs, err := st2.ListSecurityEvents(ctx, SecurityEventFilter{Kind: "ip_conflict"})
	if err != nil || len(evs) != 1 || evs[0].AckedAt == nil || *evs[0].AckedAt != 300 {
		t.Errorf("events = %+v err=%v", evs, err)
	}
	w, err := st2.CreateWebhook(ctx, Webhook{Name: "ha", URL: "http://192.168.1.18:8123/api/webhook/x", Secret: "s", Events: []string{"device.online", "*"}, Enabled: true})
	if err != nil || w.ID == 0 {
		t.Fatalf("create webhook: %+v err=%v", w, err)
	}
	if err := st2.InsertWebhookDelivery(ctx, WebhookDelivery{WebhookID: w.ID, DeliveryID: "d-1", Event: "test", Attempt: 1, Status: 200, OK: true}); err != nil {
		t.Fatal(err)
	}
	// FK integrity and cascade delete of deliveries.
	if rows, err := st2.DB().Query(`PRAGMA foreign_key_check`); err == nil {
		if rows.Next() {
			t.Error("foreign_key_check violation after 0007")
		}
		rows.Close()
	}
	if err := st2.DeleteWebhook(ctx, w.ID); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := st2.DB().QueryRow(`SELECT COUNT(*) FROM webhook_deliveries`).Scan(&n); err != nil || n != 0 {
		t.Errorf("deliveries after webhook delete = %d err=%v", n, err)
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
	if err := st3.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE version = 7`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("migration 7 rows = %d err=%v", n, err)
	}
}

func TestSecurityEventStoreOperations(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "sec.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	for i, ev := range []SecurityEvent{
		{TS: 1000, Kind: "ip_conflict", Severity: "medium", IP: "192.168.1.89"},
		{TS: 2000, Kind: "ip_conflict", Severity: "medium", IP: "192.168.1.92"},
		{TS: 3000, Kind: "gateway_mac_changed", Severity: "high", IP: "192.168.1.1"},
		{TS: 4000, Kind: "multi_ip", Severity: "info", IP: "192.168.1.45"},
	} {
		if _, err := st.InsertSecurityEvent(ctx, ev); err != nil {
			t.Fatalf("insert %d: %v", i, err)
		}
	}
	evs, err := st.ListSecurityEvents(ctx, SecurityEventFilter{From: 1500, To: 3500})
	if err != nil || len(evs) != 2 || evs[0].TS != 3000 {
		t.Errorf("filtered events = %+v err=%v", evs, err)
	}
	if n, _ := st.CountSecurityEvents(ctx, SecurityEventFilter{Kind: "ip_conflict"}); n != 2 {
		t.Errorf("count ip_conflict = %d", n)
	}
	byKind, bySev, err := st.SecurityEventCounts(ctx, SecurityEventFilter{From: 0})
	if err != nil || byKind["ip_conflict"] != 2 || bySev["high"] != 1 || bySev["info"] != 1 {
		t.Errorf("counts = %v %v err=%v", byKind, bySev, err)
	}
	if n, _ := st.CountUnackedSecurityEvents(ctx, 0, "high"); n != 1 {
		t.Errorf("unacked high = %d", n)
	}
	if _, err := st.AckAllSecurityEvents(ctx, 5000); err != nil {
		t.Fatal(err)
	}
	if n, _ := st.CountUnackedSecurityEvents(ctx, 0); n != 0 {
		t.Errorf("unacked after ack-all = %d", n)
	}
	if err := st.AckSecurityEvent(ctx, 99999, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("ack missing = %v", err)
	}
	if n, _ := st.PurgeSecurityEventsBefore(ctx, 3500); n != 3 {
		t.Errorf("purged = %d, want 3", n)
	}
	if n, _ := st.CountSecurityEvents(ctx, SecurityEventFilter{}); n != 1 {
		t.Errorf("remaining = %d", n)
	}
	if !NotificationKindValid("security") || NotificationKindValid("bogus") {
		t.Errorf("NotificationKindValid security mismatch")
	}
}

func TestWebhookStoreOperations(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "wh.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx := context.Background()
	w, err := st.CreateWebhook(ctx, Webhook{Name: "HA", URL: "http://192.168.1.18:8123/x", Secret: "sec", Events: []string{"device.online"}, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.GetWebhook(ctx, w.ID)
	if err != nil || got.Secret != "sec" || len(got.Events) != 1 || got.Events[0] != "device.online" || !got.Enabled {
		t.Errorf("get = %+v err=%v", got, err)
	}
	if n, _ := st.CountWebhooks(ctx); n != 1 {
		t.Errorf("count = %d", n)
	}
	got.Name = "HA2"
	got.Events = nil // stored as []
	got.Enabled = false
	up, err := st.UpdateWebhook(ctx, got)
	if err != nil || up.Name != "HA2" || len(up.Events) != 0 || up.Enabled {
		t.Errorf("update = %+v err=%v", up, err)
	}
	if err := st.RecordWebhookResult(ctx, w.ID, 500, "HTTP 500", 1234, 2, 1500); err != nil {
		t.Fatal(err)
	}
	got, _ = st.GetWebhook(ctx, w.ID)
	if got.LastStatus != 500 || got.LastError != "HTTP 500" || got.FailCount != 2 || got.NextRetryAt != 1500 || got.LastDeliveryAt != 1234 {
		t.Errorf("result state = %+v", got)
	}
	for i := 0; i < 3; i++ {
		if err := st.InsertWebhookDelivery(ctx, WebhookDelivery{WebhookID: w.ID, DeliveryID: "d", Event: "test", Attempt: i + 1, Status: 200, OK: true, CreatedAt: int64(100 + i)}); err != nil {
			t.Fatal(err)
		}
	}
	ds, err := st.ListWebhookDeliveries(ctx, w.ID, 2)
	if err != nil || len(ds) != 2 || ds[0].Attempt != 3 {
		t.Errorf("deliveries = %+v err=%v", ds, err)
	}
	if n, _ := st.PurgeWebhookDeliveriesBefore(ctx, 102); n != 2 {
		t.Errorf("purged deliveries = %d", n)
	}
	if _, err := st.UpdateWebhook(ctx, Webhook{ID: 99999}); !errors.Is(err, ErrNotFound) {
		t.Errorf("update missing = %v", err)
	}
	if err := st.DeleteWebhook(ctx, 99999); !errors.Is(err, ErrNotFound) {
		t.Errorf("delete missing = %v", err)
	}
	// Exposure snapshot round-trip in settings.
	if err := st.SaveExposureSnapshot(ctx, `{"available":true}`); err != nil {
		t.Fatal(err)
	}
	if doc, ok, err := st.LoadExposureSnapshot(ctx); err != nil || !ok || doc != `{"available":true}` {
		t.Errorf("exposure snapshot = %q ok=%v err=%v", doc, ok, err)
	}
}
