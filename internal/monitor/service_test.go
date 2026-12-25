package monitor

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

func newTestService(t *testing.T) (*Service, *store.Store, *notify.Center) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "monitor-test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	svc, err := New(Options{
		Store:         st,
		Center:        center,
		Iface:         scanner.InterfaceInfo{Name: "test0", IP: "192.168.1.59", MAC: "00:fa:00:00:00:01", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"},
		ProbeInterval: 45 * time.Second,
		ProbeTimeout:  200 * time.Millisecond,
		DisableActive: true,
		SkipFirstScan: true,
		BaselineHold:  time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return svc, st, center
}

func countNewDeviceNotifications(t *testing.T, st *store.Store) int {
	t.Helper()
	items, _, err := st.ListNotifications(context.Background(), 100)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, it := range items {
		if it.Kind == "new_device" {
			n++
		}
	}
	return n
}

func TestBaselineDoesNotAlertButLaterNewDeviceDoes(t *testing.T) {
	svc, st, center := newTestService(t)
	ctx := context.Background()

	// Subscribe to SSE events to verify the notification/device broadcasts.
	ch, cancel := center.Subscribe()
	defer cancel()

	// Startup baseline: device discovered during the baseline is created but
	// must NOT raise a notification.
	svc.policy.BeginBaseline()
	res := &scanResult{}
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.79", Confirmed: true, Source: "arp",
	}, res, nil); err != nil {
		t.Fatal(err)
	}
	if res.New != 1 {
		t.Fatalf("res.New = %d, want 1", res.New)
	}
	if n := countNewDeviceNotifications(t, st); n != 0 {
		t.Fatalf("baseline discovery raised %d notifications, want 0", n)
	}

	// A device already in the DB found after baseline is known: no alert.
	svc.policy.EndBaseline()
	res2 := &scanResult{}
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.79", Confirmed: true, Source: "neighbor",
	}, res2, nil); err != nil {
		t.Fatal(err)
	}
	if res2.New != 0 {
		t.Errorf("existing device counted as new: %d", res2.New)
	}
	if n := countNewDeviceNotifications(t, st); n != 0 {
		t.Fatalf("known device raised notifications: %d", n)
	}

	// A brand-new MAC after baseline alerts exactly once, within the ingest
	// call (well under the 1-minute requirement).
	res3 := &scanResult{}
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.85", Hostname: "new-laptop", Confirmed: true, Source: "arp",
	}, res3, nil); err != nil {
		t.Fatal(err)
	}
	if res3.New != 1 {
		t.Fatalf("res3.New = %d, want 1", res3.New)
	}
	if n := countNewDeviceNotifications(t, st); n != 1 {
		t.Fatalf("new device notifications = %d, want 1", n)
	}
	items, _, _ := st.ListNotifications(ctx, 10)
	if items[0].Kind != "new_device" || items[0].DeviceID == nil {
		t.Errorf("notification = %+v, want kind=new_device with device_id", items[0])
	}
	dev, err := st.GetDeviceByMAC(ctx, "aa:bb:cc:00:00:02")
	if err != nil {
		t.Fatal(err)
	}
	if items[0].DeviceID == nil || *items[0].DeviceID != dev.ID {
		t.Errorf("notification device_id = %v, want %d", items[0].DeviceID, dev.ID)
	}
	// Device identified: vendor from OUI if known, type from hostname.
	if dev.Type != scanner.TypeComputer {
		t.Errorf("type = %q, want computer (hostname new-laptop)", dev.Type)
	}
	if !dev.Online {
		t.Errorf("confirmed observation should mark device online")
	}

	// Drain SSE events and verify a notification event and device event arrived.
	sawNotification, sawDevice := false, false
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type == notify.EventNotification {
			sawNotification = true
		}
		if ev.Type == notify.EventDevice {
			sawDevice = true
		}
	}
	if !sawNotification {
		t.Error("expected a notification SSE event for the new device")
	}
	if !sawDevice {
		t.Error("expected a device SSE event")
	}

	// Another observation of the same new device does not create another
	// device row or another alert.
	res4 := &scanResult{}
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.85", Confirmed: true, Source: "neighbor",
	}, res4, nil); err != nil {
		t.Fatal(err)
	}
	if res4.New != 0 || countNewDeviceNotifications(t, st) != 1 {
		t.Errorf("second observation: new=%d notifications=%d", res4.New, countNewDeviceNotifications(t, st))
	}
}

func TestIngestIPChangeAndEvents(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()

	// Seed an existing device (simulates a device known before restart).
	old, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "02:aa:bb:cc:dd:37", IP: "192.168.1.49", Vendor: scanner.RandomMACVendor, Online: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "02:aa:bb:cc:dd:37", IP: "192.168.1.114", Hostname: "iPhone", Services: []string{"airplay"},
		Confirmed: true, Source: "mdns-query",
	}, &scanResult{}, nil); err != nil {
		t.Fatal(err)
	}
	dev, _ := st.GetDevice(ctx, old.ID)
	if dev.IP != "192.168.1.114" {
		t.Errorf("ip = %q, want 192.168.1.114", dev.IP)
	}
	if dev.Vendor != scanner.RandomMACVendor {
		t.Errorf("vendor = %q, want random MAC label", dev.Vendor)
	}
	if dev.Type != scanner.TypePhone {
		t.Errorf("type = %q, want phone", dev.Type)
	}
	if !dev.Online || dev.OnlineSince == 0 {
		t.Errorf("expected online with online_since: %+v", dev)
	}
	events, err := st.ListDeviceEvents(ctx, old.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, e := range events {
		kinds[e.Kind]++
	}
	if kinds["online"] != 1 {
		t.Errorf("online events = %d, want 1", kinds["online"])
	}
	if kinds["ip_change"] != 1 {
		t.Errorf("ip_change events = %d, want 1", kinds["ip_change"])
	}
	ips, _ := st.ListDeviceIPs(ctx, old.ID)
	if len(ips) != 2 {
		t.Errorf("ip history = %+v, want 2", ips)
	}
	// Same MAC observed again online: no extra online event.
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: "02:aa:bb:cc:dd:37", IP: "192.168.1.114", Confirmed: true, Source: "neighbor",
	}, &scanResult{}, nil); err != nil {
		t.Fatal(err)
	}
	events, _ = st.ListDeviceEvents(ctx, old.ID, 50)
	count := 0
	for _, e := range events {
		if e.Kind == "online" {
			count++
		}
	}
	if count != 1 {
		t.Errorf("online event count after repeat observation = %d, want 1", count)
	}
}

func TestDegradedCapabilitiesWithoutRawSockets(t *testing.T) {
	svc, _, _ := newTestService(t)
	caps := svc.checkCapabilities()
	if !caps.Degraded {
		t.Errorf("expected degraded mode when active probing disabled: %+v", caps)
	}
	if caps.ARP.Available || caps.ICMP.Available {
		t.Errorf("ARP/ICMP should be unavailable: %+v", caps)
	}
	if !caps.TCPProbe.Available {
		t.Errorf("TCP fallback should remain available: %+v", caps)
	}
	if len(caps.Reasons) == 0 {
		t.Errorf("expected degraded reasons")
	}
}

func TestScanStatusInitial(t *testing.T) {
	svc, _, _ := newTestService(t)
	st := svc.ScanStatus()
	if st.Running || st.ProbeIntervalSec != 45 {
		t.Errorf("initial scan status = %+v", st)
	}
}
