package monitor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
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

// fakeTailnet implements TailnetStatuser for monitor tests.
type fakeTailnet struct {
	mu   sync.Mutex
	st   *tailnet.Status
	err  error
	call int
}

func (f *fakeTailnet) Status(ctx context.Context) (*tailnet.Status, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.call++
	if f.err != nil {
		return nil, f.err
	}
	if f.st == nil {
		return &tailnet.Status{}, nil
	}
	cp := *f.st
	cp.Peers = append([]tailnet.Node(nil), f.st.Peers...)
	return &cp, nil
}

func (f *fakeTailnet) set(st *tailnet.Status, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.st, f.err = st, err
}

func tailnetStatus(peers ...tailnet.Node) *tailnet.Status {
	return &tailnet.Status{
		BackendState:   tailnet.BackendStateRunning,
		MagicDNSSuffix: "tail1234.ts.net",
		TailnetName:    "test@example.com",
		Self:           tailnet.Node{ID: "self", HostName: "x99", IPv4: "100.64.0.101", Online: true, IsSelf: true},
		Peers:          peers,
	}
}

func newTailnetTestService(t *testing.T, ft *fakeTailnet) (*Service, *store.Store, *notify.Center) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "monitor-tailnet-test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	svc, err := New(Options{
		Store:          st,
		Center:         center,
		Iface:          scanner.InterfaceInfo{Name: "test0", IP: "192.168.1.59", MAC: "00:fa:00:00:00:01", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"},
		ProbeInterval:  45 * time.Second,
		ProbeTimeout:   200 * time.Millisecond,
		DisableActive:  true,
		SkipFirstScan:  true,
		BaselineHold:   time.Millisecond,
		Tailnet:        ft,
		TailnetRefresh: time.Minute,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return svc, st, center
}

func TestTailnetBaselineThenNewPeerAlerts(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "desktop", DNSName: "desktop.ts.net", OS: "windows", IPv4: "100.64.0.109", Online: true, Active: true},
		tailnet.Node{ID: "n2", HostName: "phone", DNSName: "phone.ts.net", OS: "iOS", IPv4: "100.64.0.105", Online: true},
	), nil)
	svc, st, center := newTailnetTestService(t, ft)
	ctx := context.Background()
	svc.policy.BeginBaseline()
	ch, cancel := center.Subscribe()
	defer cancel()

	// First sync = baseline: nodes created but no alert.
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatalf("first sync: %v", err)
	}
	if n := countNewDeviceNotifications(t, st); n != 0 {
		t.Fatalf("baseline tailnet sync raised %d notifications, want 0", n)
	}
	devs, err := st.ListDevices(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 2 peers + the Tailscale Self row (本机).
	var peerDevs []scanner.Device
	for _, d := range devs {
		if d.IsSelf {
			if d.Network != scanner.NetworkTailnet || d.TailnetID != "self" || !d.Online {
				t.Errorf("self tailnet row = %+v", d)
			}
			continue
		}
		peerDevs = append(peerDevs, d)
	}
	if len(peerDevs) != 2 {
		t.Fatalf("peer devices = %d, want 2", len(peerDevs))
	}
	byKey := map[string]scanner.Device{}
	for _, d := range peerDevs {
		if d.Network != scanner.NetworkTailnet {
			t.Errorf("device network = %q, want tailnet", d.Network)
		}
		if d.MAC != "" {
			t.Errorf("tailnet device mac = %q, want empty", d.MAC)
		}
		byKey[d.TailnetID] = d
	}
	desktop := byKey["n1"]
	if desktop.Hostname != "desktop" || desktop.IP != "100.64.0.109" || desktop.OS != "windows" {
		t.Errorf("desktop device = %+v", desktop)
	}
	if desktop.Type != scanner.TypeComputer || !desktop.Online {
		t.Errorf("desktop type/online = %q/%v", desktop.Type, desktop.Online)
	}
	if desktop.TailnetDNSName != "desktop.ts.net" || desktop.OnlineSince == 0 {
		t.Errorf("desktop metadata = %+v", desktop)
	}
	phone := byKey["n2"]
	if phone.Type != scanner.TypePhone {
		t.Errorf("iOS type = %q, want phone", phone.Type)
	}
	// Events: seen + online per node (2 peers + the self tailnet row).
	var seenEvents, onlineEvents int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM device_events WHERE kind='seen'`).Scan(&seenEvents)
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM device_events WHERE kind='online'`).Scan(&onlineEvents)
	if seenEvents != 3 || onlineEvents != 3 {
		t.Errorf("events seen=%d online=%d, want 3/3", seenEvents, onlineEvents)
	}
	// SSE device events broadcast for created online devices.
	sawDevice := false
	for len(ch) > 0 {
		if ev := <-ch; ev.Type == notify.EventDevice {
			sawDevice = true
		}
	}
	if !sawDevice {
		t.Error("expected device SSE event for tailnet nodes")
	}

	// End baseline: an existing node does not alert; a new node does.
	svc.policy.EndBaseline()
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countNewDeviceNotifications(t, st); n != 0 {
		t.Fatalf("resync of known nodes raised %d notifications", n)
	}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "desktop", DNSName: "desktop.ts.net", OS: "windows", IPv4: "100.64.0.109", Online: true, Active: true},
		tailnet.Node{ID: "n2", HostName: "phone", DNSName: "phone.ts.net", OS: "iOS", IPv4: "100.64.0.105", Online: true},
		tailnet.Node{ID: "n3", HostName: "newphone", DNSName: "newphone.ts.net", OS: "android", IPv4: "100.64.9.9", Online: true},
	), nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countNewDeviceNotifications(t, st); n != 1 {
		t.Fatalf("new tailnet peer notifications = %d, want 1", n)
	}
	items, _, _ := st.ListNotifications(ctx, 10)
	if items[0].Kind != "new_device" || !strings.Contains(items[0].Body, "Tailscale") {
		t.Errorf("tailnet notification = %+v", items[0])
	}
	if items[0].DeviceID == nil {
		t.Errorf("tailnet notification missing device_id")
	}
	// Repeated sync with the same peer set does not alert again.
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	if n := countNewDeviceNotifications(t, st); n != 1 {
		t.Fatalf("repeat sync raised extra notifications: %d", n)
	}
	// ForgetTailnetNode allows re-alert after delete.
	svc.ForgetTailnetNode("n3")
	if !svc.policy.ShouldAlert("tailscale:n3", false) {
		t.Error("expected alert memory cleared for n3")
	}
}

func TestTailnetOnlineOfflineTransitions(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "laptop", OS: "linux", IPv4: "100.64.0.5", Online: true},
	), nil)
	svc, st, center := newTailnetTestService(t, ft)
	ctx := context.Background()
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	d, err := st.GetDeviceByTailnetID(ctx, "n1")
	if err != nil || !d.Online {
		t.Fatalf("device after online sync: %+v err=%v", d, err)
	}
	ch, cancel := center.Subscribe()
	defer cancel()

	// Node goes offline with a LastSeen in the past.
	lastSeen := time.Now().Add(-2 * time.Hour).UTC().Truncate(time.Second)
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "laptop", OS: "linux", IPv4: "100.64.0.5", Online: false, LastSeen: lastSeen},
	), nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	d, _ = st.GetDeviceByTailnetID(ctx, "n1")
	if d.Online || d.Disconnects != 1 || d.OnlineSince != 0 {
		t.Errorf("after offline sync: online=%v disconnects=%d online_since=%d", d.Online, d.Disconnects, d.OnlineSince)
	}
	// last_seen is monotonic: it keeps the last time we saw the node online
	// (Tailscale's LastSeen is never allowed to move it backwards).
	if d.LastSeen < lastSeen.Unix() {
		t.Errorf("offline last_seen = %d, want >= %d", d.LastSeen, lastSeen.Unix())
	}
	if d.LastSeen > time.Now().Unix()+1 {
		t.Errorf("offline last_seen = %d is in the future", d.LastSeen)
	}
	// Device ID preserved across transitions, no duplicate rows (ignoring the
	// self tailnet row).
	devs, _ := st.ListDevices(ctx)
	peers := []scanner.Device{}
	for _, dev := range devs {
		if !dev.IsSelf {
			peers = append(peers, dev)
		}
	}
	if len(peers) != 1 || peers[0].ID != d.ID {
		t.Errorf("devices after offline = %+v", peers)
	}
	// Offline event + SSE.
	events, _ := st.ListDeviceEvents(ctx, d.ID, 20)
	foundOffline := false
	for _, e := range events {
		if e.Kind == "offline" {
			foundOffline = true
		}
	}
	if !foundOffline {
		t.Error("expected offline device event row")
	}
	sawOffline := false
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type == notify.EventDevice {
			if p, ok := ev.Payload.(map[string]any); ok && p["reason"] == "offline" {
				sawOffline = true
			}
		}
	}
	if !sawOffline {
		t.Error("expected SSE device offline event")
	}
	// Back online.
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "laptop", OS: "linux", IPv4: "100.64.0.5", Online: true},
	), nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	d, _ = st.GetDeviceByTailnetID(ctx, "n1")
	if !d.Online || d.Disconnects != 1 {
		t.Errorf("after re-online: online=%v disconnects=%d", d.Online, d.Disconnects)
	}
}

func TestTailnetUnavailableAndNotDegraded(t *testing.T) {
	ft := &fakeTailnet{err: errors.New("dial unix /var/run/tailscale/tailscaled.sock: no such file or directory")}
	svc, _, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	if err := svc.syncTailnet(ctx); err == nil {
		t.Fatal("expected sync error")
	}
	caps := svc.Capabilities()
	if caps.Tailscale.Available {
		t.Errorf("tailscale capability should be unavailable: %+v", caps.Tailscale)
	}
	if caps.Tailscale.Reason == "" {
		t.Error("tailscale unavailable must include a reason")
	}
	// Tailscale being unavailable must not mark the core capabilities degraded
	// and must not appear in the degraded reasons list.
	cap2 := svc.checkCapabilities()
	if cap2.Tailscale.Available {
		t.Errorf("tailnet-capable service with nil tailnet should still report unavailable")
	}
	reasons := strings.Join(cap2.Reasons, "|")
	if strings.Contains(strings.ToLower(reasons), "tailscale") {
		t.Errorf("tailscale must not be listed in degraded reasons: %v", cap2.Reasons)
	}
	ts := svc.TailscaleStatus()
	if ts.Available || ts.Reason == "" || ts.Error == "" {
		t.Errorf("tailscale status = %+v", ts)
	}
	if ts.RefreshIntervalSec != 60 {
		t.Errorf("refresh interval = %d, want 60", ts.RefreshIntervalSec)
	}

	// Backend not Running: unavailable with backend state reason, no error.
	ft.err = nil
	ft.set(&tailnet.Status{BackendState: "Stopped"}, nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatalf("stopped backend should not error: %v", err)
	}
	ts = svc.TailscaleStatus()
	if ts.Available || !strings.Contains(ts.Reason, "Stopped") {
		t.Errorf("stopped backend status = %+v", ts)
	}
	if svc.Capabilities().Tailscale.Available {
		t.Error("capability should be unavailable when backend is Stopped")
	}
}

func TestTailnetDisabledByConfig(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "disabled.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	svc, err := New(Options{
		Store: st, DisableActive: true, SkipFirstScan: true, BaselineHold: time.Millisecond,
		TailnetDisabled: true, TailnetDisabledReason: "Tailscale 已通过 LANTERN_TAILSCALE=off 禁用",
	})
	if err != nil {
		t.Fatal(err)
	}
	svc.checkCapabilities()
	caps := svc.Capabilities()
	if caps.Tailscale.Available || !strings.Contains(caps.Tailscale.Reason, "LANTERN_TAILSCALE=off") {
		t.Errorf("disabled capability = %+v", caps.Tailscale)
	}
	// DisableActive=true makes the service degraded for an unrelated reason
	// (no raw sockets), but tailscale must never be listed among the reasons.
	if strings.Contains(strings.ToLower(strings.Join(caps.Reasons, "|")), "tailscale") {
		t.Errorf("tailscale disabled must not appear in degraded reasons: %v", caps.Reasons)
	}
	ts := svc.TailscaleStatus()
	if ts.Available || strings.Contains(ts.Reason, "off") == false {
		t.Errorf("disabled status = %+v", ts)
	}
}

func TestTailnetSyncUpdatesSystemSummary(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "a", OS: "linux", IPv4: "100.64.0.1", Online: true},
		tailnet.Node{ID: "n2", HostName: "b", OS: "linux", IPv4: "100.64.0.2", Online: false},
		tailnet.Node{ID: "n3", HostName: "c", OS: "iOS", IPv4: "100.64.0.3", Online: true},
	), nil)
	ft.st.Self.DNSName = "x99.tail1234.ts.net"
	svc, _, _ := newTailnetTestService(t, ft)
	if err := svc.syncTailnet(context.Background()); err != nil {
		t.Fatal(err)
	}
	ts := svc.TailscaleStatus()
	if !ts.Available || ts.SelfIP != "100.64.0.101" || ts.SelfHostname != "x99" || ts.PeerCount != 3 || ts.OnlineCount != 2 {
		t.Errorf("tailscale status = %+v", ts)
	}
	if ts.Tailnet != "tail1234.ts.net" || ts.LastSyncAt == 0 || ts.MagicDNSSuffix != "tail1234.ts.net" {
		t.Errorf("tailscale meta = %+v", ts)
	}
	caps := svc.Capabilities()
	if !caps.Tailscale.Available || caps.Tailscale.NodeCount != 3 || caps.Tailscale.Tailnet != "tail1234.ts.net" {
		t.Errorf("tailscale capability = %+v", caps.Tailscale)
	}
	// Syncing again with an unreachable daemon keeps the last summary but
	// flips availability off.
	ft.set(nil, errors.New("connection refused"))
	_ = svc.syncTailnet(context.Background())
	ts = svc.TailscaleStatus()
	if ts.Available || ts.SelfIP != "100.64.0.101" || ts.PeerCount != 3 || ts.Error == "" {
		t.Errorf("status after failure = %+v", ts)
	}
}

func TestTailnetPeerDisappearsMarksOffline(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "a", OS: "linux", IPv4: "100.64.0.1", Online: true},
		tailnet.Node{ID: "n2", HostName: "b", OS: "linux", IPv4: "100.64.0.2", Online: true},
	), nil)
	svc, st, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	// n2 removed from the tailnet status; n1 stays online.
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "a", OS: "linux", IPv4: "100.64.0.1", Online: true},
	), nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	n1, _ := st.GetDeviceByTailnetID(ctx, "n1")
	n2, _ := st.GetDeviceByTailnetID(ctx, "n2")
	if !n1.Online {
		t.Error("remaining peer should stay online")
	}
	if n2.Online {
		t.Error("vanished peer should be marked offline")
	}
	if n2.Disconnects != 1 {
		t.Errorf("vanished peer disconnects = %d, want 1", n2.Disconnects)
	}
	// Node returns later: same row, online again.
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "a", OS: "linux", IPv4: "100.64.0.1", Online: true},
		tailnet.Node{ID: "n2", HostName: "b", OS: "linux", IPv4: "100.64.0.2", Online: true},
	), nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	n2b, _ := st.GetDeviceByTailnetID(ctx, "n2")
	if !n2b.Online || n2b.ID != n2.ID {
		t.Errorf("returned peer = %+v (old id %d)", n2b, n2.ID)
	}
	devs, _ := st.ListDevices(ctx)
	peers := 0
	for _, dev := range devs {
		if !dev.IsSelf {
			peers++
		}
	}
	if peers != 2 {
		t.Errorf("peer devices = %d, want 2", peers)
	}
}

func TestTailnetTypeReasonAndEnrichSkipsTailnet(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "iphone-13-pro", OS: "iOS", IPv4: "100.64.0.105", Online: true},
		tailnet.Node{ID: "n2", HostName: "weird", IPv4: "100.64.0.2", Online: false},
	), nil)
	svc, st, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	n1, _ := st.GetDeviceByTailnetID(ctx, "n1")
	if n1.Type != scanner.TypePhone || !strings.Contains(n1.TypeReason, "iOS") || n1.TypeConfidence < 0.8 {
		t.Errorf("tailnet iOS node: type=%q reason=%q conf=%v", n1.Type, n1.TypeReason, n1.TypeConfidence)
	}
	n2, _ := st.GetDeviceByTailnetID(ctx, "n2")
	if n2.Type != scanner.TypeComputer || !strings.Contains(n2.TypeReason, "Tailscale") || n2.TypeConfidence <= 0 {
		t.Errorf("tailnet no-OS node: type=%q reason=%q conf=%v", n2.Type, n2.TypeReason, n2.TypeConfidence)
	}

	// enrichDevices must never touch tailnet devices (they are outside the
	// LAN and must not be port-scanned/fingerprinted).
	n1Before := n1
	svc.enrichDevices(ctx)
	n1After, _ := st.GetDeviceByTailnetID(ctx, "n1")
	if n1After.TypeReason != n1Before.TypeReason || n1After.TypeConfidence != n1Before.TypeConfidence ||
		n1After.Type != n1Before.Type || n1After.Online != n1Before.Online || len(n1After.OpenPorts) != 0 {
		t.Errorf("tailnet device changed by enrich: before=%+v after=%+v", n1Before, n1After)
	}
}
