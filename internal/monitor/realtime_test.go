package monitor

import (
	"context"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/scanner"
)

// seedDevice creates a LAN device through ingest (no SSE noise assertion here).
func seedDevice(t *testing.T, svc *Service, mac, ip string, online bool) scanner.Device {
	t.Helper()
	st := svc.opts.Store
	res := &scanResult{}
	obs := scanner.Observation{MAC: mac, IP: ip, Confirmed: false, Source: "arp"}
	if err := svc.ingest(context.Background(), obs, res, nil); err != nil {
		t.Fatalf("ingest seed device: %v", err)
	}
	d, err := st.GetDeviceByMAC(context.Background(), mac)
	if err != nil {
		t.Fatalf("get seeded device: %v", err)
	}
	if online {
		if _, _, err := st.SetOnline(context.Background(), d.ID, true, time.Now().Unix()); err != nil {
			t.Fatalf("set online: %v", err)
		}
	} else if d.Online {
		if _, _, err := st.SetOnline(context.Background(), d.ID, false, time.Now().Unix()); err != nil {
			t.Fatalf("set offline: %v", err)
		}
	}
	d, _ = st.GetDeviceByMAC(context.Background(), mac)
	return d
}

func TestRealtimeEvidenceConfirmsOfflineDeviceOnce(t *testing.T) {
	svc, st, center := newTestService(t)
	ctx := context.Background()
	ch, cancel := center.Subscribe()
	defer cancel()
	d := seedDevice(t, svc, "aa:bb:cc:00:01:01", "192.168.1.129", false)

	svc.handleRealtimeEvidence(ctx, realtimeEvidence{
		IP: d.IP, MAC: d.MAC, Source: "neighbor-event", Method: "neighbor:REACHABLE", At: time.Now(),
	})
	got, err := st.GetDevice(ctx, d.ID)
	if err != nil || !got.Online {
		t.Fatalf("device not confirmed online: %+v err=%v", got, err)
	}
	// An "online" device event must have been broadcast.
	sawOnline := false
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type == "device" {
			if payload, ok := ev.Payload.(map[string]any); ok {
				if payload["reason"] == "online" || payload["online"] == true {
					sawOnline = true
				}
			}
		}
	}
	if !sawOnline {
		t.Error("expected a device online SSE event")
	}
	// A second evidence for an already-online device must not flip or emit
	// another online event, but should advance last_seen.
	before := got.LastSeen
	time.Sleep(1100 * time.Millisecond)
	svc.handleRealtimeEvidence(ctx, realtimeEvidence{
		IP: d.IP, MAC: d.MAC, Source: "arp-sniff", Method: "arp-sniff", At: time.Now(),
	})
	after, _ := st.GetDevice(ctx, d.ID)
	if !after.Online || after.LastSeen <= before {
		t.Errorf("last_seen should advance silently while online: before=%d after=%d", before, after.LastSeen)
	}
	for len(ch) > 0 {
		ev := <-ch
		if ev.Type == "device" {
			if payload, ok := ev.Payload.(map[string]any); ok && payload["reason"] == "online" {
				t.Errorf("already-online device must not emit another online event: %+v", payload)
			}
		}
	}
	// No offline event should be created by positive evidence.
	events, _ := st.ListDeviceEvents(ctx, d.ID, 20)
	for _, e := range events {
		if e.Kind == "offline" {
			t.Errorf("unexpected offline event: %+v", e)
		}
	}
}

func TestRealtimeEvidenceDiscoversUnknownDevice(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	// Need subnet filtering (ipInSubnet) to pass.
	svc.handleRealtimeEvidence(ctx, realtimeEvidence{
		IP: "192.168.1.130", MAC: "aa:bb:cc:00:02:02", Source: "arp-sniff", Method: "arp-sniff", At: time.Now(),
	})
	got, err := st.GetDeviceByMAC(ctx, "aa:bb:cc:00:02:02")
	if err != nil {
		t.Fatalf("new device not discovered by ARP sniff evidence: %v", err)
	}
	if !got.Online || got.IP != "192.168.1.130" {
		t.Errorf("new device state: %+v", got)
	}
	// Out-of-subnet / multicast MAC evidence must be ignored.
	svc.handleRealtimeEvidence(ctx, realtimeEvidence{IP: "10.9.9.9", MAC: "aa:bb:cc:00:03:03", Source: "arp-sniff"})
	svc.handleRealtimeEvidence(ctx, realtimeEvidence{IP: "192.168.1.131", MAC: "ff:ff:ff:ff:ff:ff", Source: "arp-sniff"})
	if _, err := st.GetDeviceByMAC(ctx, "aa:bb:cc:00:03:03"); err == nil {
		t.Error("out-of-subnet evidence must not create a device")
	}
}

func TestRealtimeEvidenceKnownMACNewIPUpdatesDevice(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	d := seedDevice(t, svc, "aa:bb:cc:00:04:04", "192.168.1.132", false)
	svc.handleRealtimeEvidence(ctx, realtimeEvidence{
		IP: "192.168.1.133", MAC: d.MAC, Source: "neighbor-event", Method: "neighbor:REACHABLE",
	})
	got, err := st.GetDevice(ctx, d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Online || got.IP != "192.168.1.133" {
		t.Errorf("IP change via realtime evidence: %+v", got)
	}
}

func TestRealtimeEvidenceIPConflictNotConfirmed(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	owner := seedDevice(t, svc, "aa:bb:cc:00:05:05", "192.168.1.134", false)
	// A different MAC claims the owner's IP: must not confirm the owner or
	// create a new device row for the conflicting claim.
	svc.handleRealtimeEvidence(ctx, realtimeEvidence{
		IP: owner.IP, MAC: "aa:bb:cc:00:05:ff", Source: "arp-sniff", Method: "arp-sniff",
	})
	got, _ := st.GetDevice(ctx, owner.ID)
	if got.Online {
		t.Error("owner must not be confirmed by a different MAC")
	}
	if _, err := st.GetDeviceByMAC(ctx, "aa:bb:cc:00:05:ff"); err == nil {
		t.Error("conflicting MAC must not create a device")
	}
}

func TestRealtimeNeighborEventOfflineHintDoesNotFlipOffline(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	d := seedDevice(t, svc, "aa:bb:cc:00:06:06", "192.168.1.135", true)
	svc.onNeighborEvent(ctx, scanner.NeighborEvent{
		Kind: scanner.NeighborEventDel, Family: 2, IfIndex: 1, IP: d.IP, MAC: d.MAC, State: "STALE",
	})
	got, _ := st.GetDevice(ctx, d.ID)
	if !got.Online {
		t.Error("neighbor DEL hint must not flip device offline")
	}
	// The hint is recorded for fast probing.
	hints := svc.snapshotHints()
	if len(hints) == 0 {
		t.Error("expected a recorded offline hint")
	}
	// Positive neighbor event is queued (drain the loop manually).
	svc.onNeighborEvent(ctx, scanner.NeighborEvent{
		Kind: scanner.NeighborEventNew, Family: 2, IfIndex: 1, IP: d.IP, MAC: d.MAC, State: "REACHABLE",
	})
	select {
	case ev := <-svc.realtimeCh:
		if ev.Source != "neighbor-event" || ev.Method != "neighbor:REACHABLE" {
			t.Errorf("unexpected queued evidence: %+v", ev)
		}
	case <-time.After(time.Second):
		t.Fatal("positive neighbor event was not queued")
	}
}

func TestFastProbeSelection(t *testing.T) {
	now := time.Unix(10000, 0)
	devices := []scanner.Device{
		{ID: 1, MAC: "aa:bb:cc:00:07:01", IP: "192.168.1.136", Online: false}, // recent offline
		{ID: 2, MAC: "aa:bb:cc:00:07:02", IP: "192.168.1.137", Online: false}, // old offline
		{ID: 3, MAC: "aa:bb:cc:00:07:03", IP: "192.168.1.138", Online: true},  // online
		{ID: 4, MAC: "aa:bb:cc:00:07:04", IP: "192.168.1.139", Online: false}, // hint only
		{ID: 5, MAC: "aa:bb:cc:00:07:05", IP: "", Online: false},              // no IP
		{ID: 6, MAC: "", IP: "192.168.1.142", Online: false, Network: scanner.NetworkTailnet},
		{ID: 7, MAC: "aa:bb:cc:00:07:07", IP: "192.168.1.143", Online: false, IsSelf: true},
		{ID: 8, MAC: "aa:bb:cc:00:07:08", IP: "10.9.9.9", Online: false}, // outside subnet
	}
	offlineSince := map[int64]int64{
		1: now.Add(-2 * time.Minute).Unix(),
		2: now.Add(-20 * time.Minute).Unix(),
	}
	hints := map[string]time.Time{
		"ip:192.168.1.139": now.Add(-30 * time.Second),
	}
	got := selectFastProbeCandidates(devices, offlineSince, hints, 5*time.Minute, now, func(ip string) bool {
		return len(ip) >= 10 && ip[:10] == "192.168.1."
	})
	ids := map[int64]bool{}
	for _, c := range got {
		ids[c.device.ID] = true
	}
	if len(got) != 2 || !ids[1] || !ids[4] {
		t.Fatalf("candidates = %+v, want devices 1 and 4", ids)
	}
	for _, c := range got {
		if c.device.ID == 4 && !c.hintOnly {
			t.Error("device 4 should be selected via hint")
		}
	}
	// Window 0 (disabled) selects nothing.
	if got := selectFastProbeCandidates(devices, offlineSince, hints, 0, now, nil); len(got) != 0 {
		t.Errorf("disabled window selected %d devices", len(got))
	}
}

func TestFastProbeTickConfirmsOnSuccessOnly(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	svc.opts.FastProbeInterval = 50 * time.Millisecond
	svc.opts.RecentOfflineWindow = 5 * time.Minute

	recent := seedDevice(t, svc, "aa:bb:cc:00:08:01", "192.168.1.144", false)
	old := seedDevice(t, svc, "aa:bb:cc:00:08:02", "192.168.1.145", false)
	// Recently offline: offline event now. Old offline: offline event long ago.
	st.AddDeviceEventAt(ctx, recent.ID, "offline", "test", "", time.Now().Unix())
	st.AddDeviceEventAt(ctx, old.ID, "offline", "test", "", time.Now().Add(-30*time.Minute).Unix())

	var probed []int64
	svc.fastProbeFn = func(ctx context.Context, d scanner.Device) scanner.ProbeResult {
		probed = append(probed, d.ID)
		if d.ID == recent.ID {
			return scanner.ProbeResult{IP: d.IP, Online: true, Method: "icmp"}
		}
		return scanner.ProbeResult{IP: d.IP, Online: false, Method: "none"}
	}
	// Tracker must know the devices' current offline state.
	svc.tracker.Sync(recent.ID, false, time.Now())
	svc.tracker.Sync(old.ID, false, time.Now())

	svc.runFastProbeTick(ctx)
	if len(probed) != 1 || probed[0] != recent.ID {
		t.Fatalf("probed = %v, want only recent offline device %d", probed, recent.ID)
	}
	got, _ := st.GetDevice(ctx, recent.ID)
	if !got.Online {
		t.Error("fast probe success must flip the device online immediately")
	}
	// Failed/missed devices must NOT accrue tracker misses or offline events.
	if m := svc.tracker.Misses(old.ID); m != 0 {
		t.Errorf("old device misses = %d, want 0", m)
	}
}

func TestFastProbeFailureDoesNotMissOrFlip(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	svc.opts.RecentOfflineWindow = 5 * time.Minute

	d := seedDevice(t, svc, "aa:bb:cc:00:09:01", "192.168.1.146", false)
	st.AddDeviceEventAt(ctx, d.ID, "offline", "test", "", time.Now().Unix())
	svc.tracker.Sync(d.ID, false, time.Now())
	soFar := svc.tracker.Misses(d.ID)

	svc.fastProbeFn = func(ctx context.Context, dev scanner.Device) scanner.ProbeResult {
		return scanner.ProbeResult{IP: dev.IP, Online: false, Method: "none"}
	}
	eventsBefore, _ := st.ListDeviceEvents(ctx, d.ID, 100)
	for i := 0; i < 3; i++ {
		svc.runFastProbeTick(ctx)
	}
	if m := svc.tracker.Misses(d.ID); m != soFar {
		t.Errorf("failed fast probes changed misses: %d -> %d", soFar, m)
	}
	got, _ := st.GetDevice(ctx, d.ID)
	if got.Online {
		t.Error("failed fast probe must not mark online")
	}
	eventsAfter, _ := st.ListDeviceEvents(ctx, d.ID, 100)
	offBefore, offAfter := 0, 0
	for _, e := range eventsBefore {
		if e.Kind == "offline" {
			offBefore++
		}
	}
	for _, e := range eventsAfter {
		if e.Kind == "offline" {
			offAfter++
		}
	}
	if offAfter != offBefore {
		t.Errorf("failed fast probe created offline events: %d -> %d", offBefore, offAfter)
	}
}

func TestFastProbeLoopStopsOnCancel(t *testing.T) {
	svc, _, _ := newTestService(t)
	svc.opts.FastProbeInterval = 10 * time.Millisecond
	svc.opts.RecentOfflineWindow = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { svc.fastProbeLoop(ctx); close(done) }()
	time.Sleep(30 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("fastProbeLoop did not exit on cancel")
	}
}

func TestScanStatusFastProbeFields(t *testing.T) {
	svc, _, _ := newTestService(t)
	// Default test service has zero FastProbeInterval -> disabled.
	st := svc.ScanStatus()
	if st.FastProbeEnabled || st.FastProbeIntervalSec != 0 || st.RecentOfflineWindowSec != 0 {
		t.Errorf("expected disabled fast probe status, got %+v", st)
	}
	svc.opts.FastProbeInterval = 5 * time.Second
	svc.opts.RecentOfflineWindow = 5 * time.Minute
	st = svc.ScanStatus()
	if !st.FastProbeEnabled || st.FastProbeIntervalSec != 5 || st.RecentOfflineWindowSec != 300 {
		t.Errorf("enabled fast probe status = %+v", st)
	}
}
