package monitor

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
)

// drainDeviceEvents collects device SSE payloads (reason -> devices) from ch.
func drainDeviceEvents(ch <-chan notify.Event) []map[string]any {
	var out []map[string]any
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type != notify.EventDevice {
			continue
		}
		if pm, ok := ev.Payload.(map[string]any); ok {
			out = append(out, pm)
		}
	}
	return out
}

func TestSelfSyncLANAndTailnetPair(t *testing.T) {
	ft := &fakeTailnet{}
	st := tailnetStatus(
		tailnet.Node{ID: "nPeer", HostName: "laptop", OS: "linux", IPv4: "100.64.0.5", Online: true},
	)
	st.Self = tailnet.Node{
		ID: "nSelf00000000001", HostName: "lantern-host", DNSName: "lantern-host.example-tailnet.ts.net",
		OS: "linux", IPv4: "100.64.0.101", Online: true, IsSelf: true,
		Created: time.Unix(1700000000, 0),
	}
	ft.set(st, nil)
	svc, storeRef, center := newTailnetTestService(t, ft)
	ctx := context.Background()
	ch, cancel := center.Subscribe()
	defer cancel()

	// No baseline is active: creating the self rows must never alert.
	if err := svc.SyncSelf(ctx); err != nil {
		t.Fatalf("SyncSelf: %v", err)
	}
	lan, err := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	if err != nil {
		t.Fatalf("lan self missing: %v", err)
	}
	if lan.IP != "192.168.1.59" || lan.MAC != "00:fa:00:00:00:01" || !lan.IsSelf || lan.IsGateway ||
		lan.Name != "本机" || lan.Vendor != "LANtern 本机" || lan.Type != scanner.TypeComputer ||
		lan.TypeReason != "LANtern 运行所在主机" || !lan.Online || lan.Network != scanner.NetworkLAN {
		t.Errorf("lan self = %+v", lan)
	}
	if lan.Hostname == "" {
		t.Errorf("lan self hostname empty")
	}
	// The exact hostname comes from os.Hostname() (or the iface name fallback).
	if h, err := os.Hostname(); err == nil && h != "" && lan.Hostname != h {
		t.Errorf("lan self hostname = %q, want os.Hostname %q", lan.Hostname, h)
	}

	// Tailscale sync creates the tailnet self row and forces the self link.
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatalf("syncTailnet: %v", err)
	}
	tn, err := storeRef.GetSelfDevice(ctx, scanner.NetworkTailnet)
	if err != nil {
		t.Fatalf("tailnet self missing: %v", err)
	}
	if tn.TailnetID != "nSelf00000000001" || tn.IP != "100.64.0.101" || tn.Hostname != "lantern-host" ||
		tn.TailnetDNSName != "lantern-host.example-tailnet.ts.net" || tn.OS != "linux" ||
		tn.Type != scanner.TypeComputer || len(tn.Services) != 1 || tn.Services[0] != "tailscale" ||
		!tn.Online || !tn.IsSelf || tn.Name != "本机" {
		t.Errorf("tailnet self = %+v", tn)
	}
	// first_seen uses the Tailscale Self Created timestamp.
	if tn.FirstSeen != 1700000000 {
		t.Errorf("tailnet self first_seen = %d, want 1700000000", tn.FirstSeen)
	}

	// Both devices carry the forced self link.
	lanView, _ := storeRef.GetDevice(ctx, lan.ID)
	tnView, _ := storeRef.GetDevice(ctx, tn.ID)
	if lanView.Link == nil || lanView.Link.Source != scanner.LinkSourceSelf ||
		lanView.Link.Confidence != scanner.LinkConfidenceStrong ||
		lanView.Link.Reason != "LANtern 本机（同一主机）" || lanView.Link.LinkedDeviceID != tn.ID {
		t.Errorf("lan self link = %+v", lanView.Link)
	}
	if lanView.Link != nil && (!lanView.Link.LinkedDevice.IsSelf || lanView.Link.LinkedDevice.Network != scanner.NetworkTailnet) {
		t.Errorf("lan self linked summary = %+v", lanView.Link.LinkedDevice)
	}
	if tnView.Link == nil || tnView.Link.Source != scanner.LinkSourceSelf || tnView.Link.LinkedDeviceID != lan.ID {
		t.Errorf("tailnet self link = %+v", tnView.Link)
	}
	if tnView.Link != nil && (!tnView.Link.LinkedDevice.IsSelf || tnView.Link.LinkedDevice.Network != scanner.NetworkLAN) {
		t.Errorf("tailnet self linked summary = %+v", tnView.Link.LinkedDevice)
	}
	// Link rows: 1 self row + peer links (none here).
	links, _ := storeRef.ListDeviceLinks(ctx)
	if len(links) != 1 || links[0].Source != scanner.LinkSourceSelf ||
		links[0].LanDeviceID != lan.ID || links[0].TailnetDeviceID != tn.ID {
		t.Errorf("device_links = %+v", links)
	}

	// No new_device notification for self rows.
	if n := countNewDeviceNotifications(t, storeRef); n != 0 {
		t.Errorf("self sync raised %d new_device notifications, want 0", n)
	}
	// SSE: creation broadcast device events carrying is_self.
	events := drainDeviceEvents(ch)
	sawLan, sawTN := false, false
	for _, pm := range events {
		dev, _ := pm["device"].(scanner.Device)
		if dev.IsSelf && dev.Network == scanner.NetworkLAN {
			sawLan = true
		}
		if dev.IsSelf && dev.Network == scanner.NetworkTailnet {
			sawTN = true
		}
	}
	if !sawLan || !sawTN {
		t.Errorf("missing self SSE device events: lan=%v tailnet=%v (%+v)", sawLan, sawTN, events)
	}
	// Tailscale summary semantics unchanged: PeerCount excludes Self.
	ts := svc.TailscaleStatus()
	if ts.PeerCount != 1 || ts.SelfIP != "100.64.0.101" || ts.SelfHostname != "lantern-host" {
		t.Errorf("tailscale status = %+v", ts)
	}
	// Devices list: the two self rows come first and are linked.
	devs, _ := storeRef.ListDevices(ctx)
	if len(devs) != 3 || !devs[0].IsSelf || !devs[1].IsSelf || devs[2].IsSelf {
		t.Errorf("ListDevices order = %+v", devs)
	}

	// Second sync is a no-op: no new SSE device events, no duplicates, and
	// user-assigned name survives.
	newName := "我的主机"
	if err := storeRef.PatchDeviceMeta(ctx, lan.ID, store.DeviceMetaPatch{Name: &newName}); err != nil {
		t.Fatal(err)
	}
	drainDeviceEvents(ch)
	if err := svc.SyncSelf(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	if evs := drainDeviceEvents(ch); len(evs) != 0 {
		t.Errorf("idempotent self sync broadcast events: %+v", evs)
	}
	lanAgain, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	if lanAgain.Name != "我的主机" || lanAgain.ID != lan.ID {
		t.Errorf("lan self name/id changed: %+v", lanAgain)
	}
	if n := countNewDeviceNotifications(t, storeRef); n != 0 {
		t.Errorf("repeat sync raised notifications: %d", n)
	}
}

func TestSelfLANExistsWithoutTailscale(t *testing.T) {
	// Tailscale disabled: the LAN self row must still be created (Start runs
	// the self sync before the tailnet loop) and stay online.
	svc, storeRef, center := newTailnetTestService(t, &fakeTailnet{})
	svc.tailnet = nil
	ctx := context.Background()
	if err := svc.SyncSelf(ctx); err != nil {
		t.Fatalf("SyncSelf: %v", err)
	}
	lan, err := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	if err != nil {
		t.Fatalf("lan self missing without tailscale: %v", err)
	}
	if !lan.Online || lan.IP != "192.168.1.59" || lan.Name != "本机" {
		t.Errorf("lan self = %+v", lan)
	}
	if _, err := storeRef.GetSelfDevice(ctx, scanner.NetworkTailnet); err == nil {
		t.Errorf("tailnet self row created without tailscale")
	}
	if evs := drainDeviceEvents(centerSub(t, center)); len(evs) > 0 {
		t.Logf("events: %+v", evs)
	}

	// Start() with TailnetDisabled creates the LAN self row immediately (no
	// first scan needed) and marks no tailnet self row.
	st, err := store.Open(t.TempDir() + "/self-disabled.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center2 := notify.NewCenter(st)
	svc2, err := New(Options{
		Store: st, Center: center2,
		Iface:         scanner.InterfaceInfo{Name: "test0", IP: "192.168.1.59", MAC: "00:fa:00:00:00:01", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"},
		ProbeInterval: 45 * time.Second, ProbeTimeout: 200 * time.Millisecond,
		DisableActive: true, SkipFirstScan: true, BaselineHold: time.Millisecond,
		TailnetDisabled: true, TailnetDisabledReason: "Tailscale 已通过 LANTERN_TAILSCALE=off 禁用",
	})
	if err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(context.Background())
	if err := svc2.Start(runCtx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	lan2, err := st.GetSelfDevice(context.Background(), scanner.NetworkLAN)
	cancel()
	svc2.Stop()
	if err != nil || !lan2.Online || !lan2.IsSelf {
		t.Fatalf("Start with tailscale disabled: lan self = %+v err=%v", lan2, err)
	}
	if _, err := st.GetSelfDevice(context.Background(), scanner.NetworkTailnet); err == nil {
		t.Errorf("tailnet self row should not exist when tailscale is disabled")
	}
	if n := countNewDeviceNotifications(t, st); n != 0 {
		t.Errorf("Start self sync raised %d notifications", n)
	}
}

func centerSub(t *testing.T, center *notify.Center) <-chan notify.Event {
	t.Helper()
	ch, cancel := center.Subscribe()
	t.Cleanup(cancel)
	return ch
}

func TestSelfTailnetUnavailableMarksOfflineAndKeepsRow(t *testing.T) {
	ft := &fakeTailnet{}
	st := tailnetStatus()
	st.Self = tailnet.Node{
		ID: "nSelf", HostName: "lantern-host", DNSName: "lantern-host.tail.ts.net",
		OS: "linux", IPv4: "100.64.0.101", Online: true, IsSelf: true,
	}
	ft.set(st, nil)
	svc, storeRef, center := newTailnetTestService(t, ft)
	ctx := context.Background()
	if err := svc.SyncSelf(ctx); err != nil {
		t.Fatal(err)
	}
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	tn, err := storeRef.GetSelfDevice(ctx, scanner.NetworkTailnet)
	if err != nil || !tn.Online {
		t.Fatalf("tailnet self online: %+v err=%v", tn, err)
	}
	svc.policy.EndBaseline()
	ch, cancel := center.Subscribe()
	defer cancel()

	// Socket error: keep the row, mark it offline, broadcast offline SSE.
	ft.set(nil, errFake("dial unix /var/run/tailscale/tailscaled.sock: no such file or directory"))
	if err := svc.syncTailnet(ctx); err == nil {
		t.Fatal("expected sync error")
	}
	tnOff, err := storeRef.GetSelfDevice(ctx, scanner.NetworkTailnet)
	if err != nil || tnOff.Online || tnOff.ID != tn.ID || tnOff.TailnetID != "nSelf" {
		t.Fatalf("tailnet self after failure = %+v err=%v", tnOff, err)
	}
	var sawOffline bool
	for _, pm := range drainDeviceEvents(ch) {
		if pm["reason"] == "offline" {
			if dev, ok := pm["device"].(scanner.Device); ok && dev.IsSelf && dev.Network == scanner.NetworkTailnet && !dev.Online {
				sawOffline = true
			}
		}
	}
	if !sawOffline {
		t.Error("expected SSE offline event for self tailnet row")
	}
	// LAN self row stays online and untouched by the tailnet outage.
	lan, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	if !lan.Online || !lan.IsSelf {
		t.Errorf("lan self should stay online: %+v", lan)
	}
	if n := countNewDeviceNotifications(t, storeRef); n != 0 {
		t.Errorf("tailnet failure raised %d notifications", n)
	}
	// BackendState Running again -> self tailnet row online again (same row).
	ft.set(st, nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	tnBack, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkTailnet)
	if !tnBack.Online || tnBack.ID != tn.ID || tnBack.Disconnects != 1 {
		t.Errorf("tailnet self after reconnect = %+v", tnBack)
	}
	// Not connected (Stopped): offline with reason.
	ft.set(&tailnet.Status{BackendState: "Stopped", Self: st.Self}, nil)
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatalf("stopped backend should not error: %v", err)
	}
	tnStopped, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkTailnet)
	if tnStopped.Online {
		t.Errorf("tailnet self should be offline when backend Stopped: %+v", tnStopped)
	}
}

type errFake string

func (e errFake) Error() string { return string(e) }

func TestSelfLANIPChangeWritesEventAndSSE(t *testing.T) {
	ft := &fakeTailnet{}
	svc, storeRef, center := newTailnetTestService(t, ft)
	ctx := context.Background()
	if err := svc.SyncSelf(ctx); err != nil {
		t.Fatal(err)
	}
	lan, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	ch, cancel := center.Subscribe()
	defer cancel()

	// Simulate a DHCP change: the interface reports a new IP.
	svc.opts.Iface.IP = "192.168.1.115"
	if err := svc.SyncSelf(ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	if got.ID != lan.ID || got.IP != "192.168.1.115" {
		t.Fatalf("self lan after ip change = %+v", got)
	}
	// ip_change event row + ip history.
	events, _ := storeRef.ListDeviceEvents(ctx, lan.ID, 20)
	var sawIPChange bool
	for _, e := range events {
		if e.Kind == "ip_change" && e.Detail == "IP 变更 192.168.1.59 → 192.168.1.115" {
			sawIPChange = true
		}
	}
	if !sawIPChange {
		t.Errorf("missing ip_change event: %+v", events)
	}
	ips, _ := storeRef.ListDeviceIPs(ctx, lan.ID)
	if len(ips) < 2 {
		t.Errorf("ip history = %+v", ips)
	}
	var sawSSE bool
	for _, pm := range drainDeviceEvents(ch) {
		if pm["reason"] == "ip_change" {
			if dev, ok := pm["device"].(scanner.Device); ok && dev.IsSelf && dev.IP == "192.168.1.115" && dev.Network == scanner.NetworkLAN {
				sawSSE = true
			}
		}
	}
	if !sawSSE {
		t.Error("expected SSE device event reason ip_change for self row")
	}
	if n := countNewDeviceNotifications(t, storeRef); n != 0 {
		t.Errorf("ip change raised %d notifications", n)
	}
	// No-op sync after the change broadcasts nothing.
	drainDeviceEvents(ch)
	if err := svc.SyncSelf(ctx); err != nil {
		t.Fatal(err)
	}
	if evs := drainDeviceEvents(ch); len(evs) != 0 {
		t.Errorf("unchanged self sync broadcast: %+v", evs)
	}
}

func TestSelfNotProbedNotEnrichedAndNoMerge(t *testing.T) {
	ft := &fakeTailnet{}
	svc, storeRef, _ := newTailnetTestService(t, ft)
	ctx := context.Background()
	if err := svc.SyncSelf(ctx); err != nil {
		t.Fatal(err)
	}
	lan, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	// An Apple random-MAC device with the same hostname/model as the self row
	// must not merge with it (nor vice versa).
	randDev, err := storeRef.UpsertDevice(ctx, scanner.Device{
		MAC: "02:aa:bb:cc:dd:41", IP: "192.168.1.106", Hostname: lan.Hostname,
		Vendor: scanner.RandomMACVendor, Model: "J617AP", Type: scanner.TypePhone,
		Services: []string{"companion-link"}, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := svc.RecomputeMerges(ctx); err != nil {
		t.Fatal(err)
	}
	merges, _ := storeRef.ListActiveDeviceMerges(ctx)
	for _, m := range merges {
		if m.PrimaryDeviceID == lan.ID || m.MergedDeviceID == lan.ID {
			t.Errorf("self row merged: %+v", m)
		}
	}
	if len(merges) != 0 {
		t.Errorf("unexpected merges: %+v", merges)
	}

	// ingest with the self MAC/IP must not create a duplicate or touch the row.
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: lan.MAC, IP: lan.IP, Hostname: "hijack", Services: []string{"smb"},
		Confirmed: true, Source: "arp",
	}, &scanResult{}, nil); err != nil {
		t.Fatal(err)
	}
	after, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	if after.Hostname != lan.Hostname || len(after.Services) != 0 {
		t.Errorf("self row modified by ingest: %+v", after)
	}
	devices, _ := storeRef.ListDevices(ctx)
	if len(devices) != 2 { // self LAN + randDev (no duplicate self)
		t.Errorf("devices after self ingest = %d, want 2", len(devices))
	}

	// enrichDevices must not classify/probe the self row.
	if err := storeRef.UpdateDeviceIdentity(ctx, randDev.ID, store.DeviceIdentity{}); err != nil {
		t.Fatal(err)
	}
	before, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	svc.enrichDevices(ctx)
	afterEnrich, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	if afterEnrich.TypeReason != before.TypeReason || afterEnrich.Hostname != before.Hostname ||
		len(afterEnrich.OpenPorts) != 0 || afterEnrich.Type != before.Type {
		t.Errorf("self row changed by enrich: before=%+v after=%+v", before, afterEnrich)
	}

	// The probe round skips self rows: the self row stays online and no probe
	// is attempted for its IP (no tracker state/offline flip).
	svc.runProbeRound(ctx)
	afterProbe, _ := storeRef.GetSelfDevice(ctx, scanner.NetworkLAN)
	if !afterProbe.Online || afterProbe.Disconnects != 0 {
		t.Errorf("self row changed by probe round: %+v", afterProbe)
	}
}
