package monitor

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
)

// fakeWatcher implements TailnetWatcher with an injectable stream function.
type fakeWatcher struct {
	mu  sync.Mutex
	run func(ctx context.Context, onEvent func(tailnet.WatchEvent) error) error
}

func (f *fakeWatcher) Watch(ctx context.Context, onEvent func(tailnet.WatchEvent) error) error {
	f.mu.Lock()
	run := f.run
	f.mu.Unlock()
	if run == nil {
		<-ctx.Done()
		return nil
	}
	return run(ctx, onEvent)
}

func (f *fakeWatcher) set(run func(ctx context.Context, onEvent func(tailnet.WatchEvent) error) error) {
	f.mu.Lock()
	f.run = run
	f.mu.Unlock()
}

func newTailnetWatchTestService(t *testing.T, ft *fakeTailnet, fw *fakeWatcher) (*Service, *store.Store, *notify.Center) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "monitor-tailnet-watch-test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	svc, err := New(Options{
		Store:                  st,
		Center:                 center,
		Iface:                  scanner.InterfaceInfo{Name: "test0", IP: "192.168.1.59", MAC: "00:fa:00:00:00:01", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"},
		ProbeInterval:          45 * time.Second,
		ProbeTimeout:           200 * time.Millisecond,
		DisableActive:          true,
		SkipFirstScan:          true,
		BaselineHold:           time.Millisecond,
		Tailnet:                ft,
		TailnetWatch:           fw,
		TailnetRefresh:         time.Minute,
		TailnetWatchBackoffMin: 5 * time.Millisecond,
		TailnetWatchBackoffMax: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("new service: %v", err)
	}
	return svc, st, center
}

// waitFor polls cond until true or the timeout expires.
func waitFor(t *testing.T, timeout time.Duration, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", msg)
}

// TestTailnetWatchEventAppliesOnlineOfflineImmediately verifies that a watch
// event updates device online state, writes a device event and broadcasts SSE
// without waiting for the periodic poll.
func TestTailnetWatchEventAppliesOnlineOfflineImmediately(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "laptop", DNSName: "laptop.ts.net", OS: "linux", IPv4: "100.64.0.5", Online: true},
	), nil)
	fw := &fakeWatcher{}
	svc, st, center := newTailnetWatchTestService(t, ft, fw)
	ctx := context.Background()
	// Baseline poll (same as startup sync): node n1 exists online.
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	ch, cancel := center.Subscribe()
	defer cancel()

	// Drain SSE from the baseline sync.
	for len(ch) > 0 {
		<-ch
	}

	// Watch pushes an offline snapshot for n1.
	offline := &tailnet.Status{
		BackendState:   tailnet.BackendStateRunning,
		MagicDNSSuffix: "tail1234.ts.net",
		TailnetName:    "test@example.com",
		Self:           tailnet.Node{ID: "self", HostName: "x99", IPv4: "100.64.0.101", Online: true, IsSelf: true},
		Peers: []tailnet.Node{
			{ID: "n1", HostName: "laptop", DNSName: "laptop.ts.net", OS: "linux", IPv4: "100.64.0.5", Online: false},
		},
	}
	start := time.Now()
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventDelta, Snapshot: offline}); err != nil {
		t.Fatal(err)
	}
	d, err := st.GetDeviceByTailnetID(ctx, "n1")
	if err != nil || d.Online {
		t.Fatalf("device after watch offline: %+v err=%v", d, err)
	}
	if d.Disconnects != 1 {
		t.Errorf("disconnects = %d, want 1", d.Disconnects)
	}
	// Offline device event row written.
	events, _ := st.ListDeviceEvents(ctx, d.ID, 20)
	foundOffline := false
	for _, e := range events {
		if e.Kind == "offline" {
			foundOffline = true
		}
	}
	if !foundOffline {
		t.Error("expected offline device event from watch apply")
	}
	// SSE device offline broadcast.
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
		t.Error("expected SSE device offline event from watch apply")
	}
	// No new_device alert for an existing node toggling offline.
	if n := countNewDeviceNotifications(t, st); n != 0 {
		t.Errorf("offline toggle raised %d notifications, want 0", n)
	}
	// Back online via watch.
	online := *offline
	online.Peers = []tailnet.Node{
		{ID: "n1", HostName: "laptop", DNSName: "laptop.ts.net", OS: "linux", IPv4: "100.64.0.5", Online: true},
	}
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventDelta, Snapshot: &online}); err != nil {
		t.Fatal(err)
	}
	d, _ = st.GetDeviceByTailnetID(ctx, "n1")
	if !d.Online || d.Disconnects != 1 {
		t.Errorf("device after watch online: online=%v disconnects=%d", d.Online, d.Disconnects)
	}
	if time.Since(start) > 2*time.Second {
		t.Errorf("watch apply took too long: %s", time.Since(start))
	}
	// Idempotent: applying the same snapshot again writes no extra events.
	before, _ := st.ListDeviceEvents(ctx, d.ID, 100)
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventDelta, Snapshot: &online}); err != nil {
		t.Fatal(err)
	}
	after, _ := st.ListDeviceEvents(ctx, d.ID, 100)
	if len(after) != len(before) {
		t.Errorf("repeated snapshot wrote %d extra events", len(after)-len(before))
	}
}

// TestTailnetWatchFirstSnapshotIsBaseline verifies the first watch snapshot
// creates devices silently (baseline) and a later new peer alerts once.
func TestTailnetWatchFirstSnapshotIsBaseline(t *testing.T) {
	ft := &fakeTailnet{}
	// Poll has not succeeded yet; only the watch stream provides snapshots.
	ft.set(nil, errors.New("not used"))
	fw := &fakeWatcher{}
	svc, st, _ := newTailnetWatchTestService(t, ft, fw)
	ctx := context.Background()
	svc.policy.BeginBaseline()

	snap := &tailnet.Status{
		BackendState:   tailnet.BackendStateRunning,
		MagicDNSSuffix: "tail1234.ts.net",
		TailnetName:    "test@example.com",
		Self:           tailnet.Node{ID: "self", HostName: "x99", IPv4: "100.64.0.101", Online: true, IsSelf: true},
		Peers: []tailnet.Node{
			{ID: "n1", HostName: "desktop", DNSName: "desktop.ts.net", OS: "windows", IPv4: "100.64.0.109", Online: true},
			{ID: "n2", HostName: "phone", DNSName: "phone.ts.net", OS: "iOS", IPv4: "100.64.0.105", Online: true},
		},
	}
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventInitialStatus, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if n := countNewDeviceNotifications(t, st); n != 0 {
		t.Fatalf("baseline watch snapshot raised %d notifications, want 0", n)
	}
	devs, _ := st.ListDevices(ctx)
	peers := 0
	for _, d := range devs {
		if !d.IsSelf && d.Network == scanner.NetworkTailnet {
			peers++
		}
	}
	if peers != 2 {
		t.Fatalf("tailnet peer devices = %d, want 2", peers)
	}
	if !svc.TailscaleStatus().Available {
		t.Errorf("tailscale status should be available after watch snapshot: %+v", svc.TailscaleStatus())
	}

	// End baseline: a new peer in a watch delta alerts once, not on repeat.
	svc.policy.EndBaseline()
	snap.Peers = append(snap.Peers, tailnet.Node{ID: "n3", HostName: "newphone", DNSName: "newphone.ts.net", OS: "android", IPv4: "100.64.9.9", Online: true})
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventDelta, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if n := countNewDeviceNotifications(t, st); n != 1 {
		t.Fatalf("new peer via watch notifications = %d, want 1", n)
	}
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventDelta, Snapshot: snap}); err != nil {
		t.Fatal(err)
	}
	if n := countNewDeviceNotifications(t, st); n != 1 {
		t.Fatalf("repeat watch snapshot raised extra notifications: %d", n)
	}
}

// TestTailnetWatchEmptyPeersGuard verifies an empty peer table from the watch
// (tailscaled reconnecting) does not mark every known node offline.
func TestTailnetWatchEmptyPeersGuard(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "a", OS: "linux", IPv4: "100.64.0.1", Online: true},
		tailnet.Node{ID: "n2", HostName: "b", OS: "linux", IPv4: "100.64.0.2", Online: true},
	), nil)
	fw := &fakeWatcher{}
	svc, st, _ := newTailnetWatchTestService(t, ft, fw)
	ctx := context.Background()
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	empty := &tailnet.Status{
		BackendState: tailnet.BackendStateRunning,
		Self:         tailnet.Node{ID: "self", HostName: "x99", IPv4: "100.64.0.101", Online: true, IsSelf: true},
		Peers:        nil,
	}
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventDelta, Snapshot: empty}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"n1", "n2"} {
		d, err := st.GetDeviceByTailnetID(ctx, id)
		if err != nil {
			t.Fatalf("%s: %v", id, err)
		}
		if !d.Online {
			t.Errorf("empty peer table must not mark %s offline: %+v", id, d)
		}
	}
	// A non-empty table missing n2 marks n2 offline (same semantics as poll).
	one := *empty
	one.Peers = []tailnet.Node{{ID: "n1", HostName: "a", OS: "linux", IPv4: "100.64.0.1", Online: true}}
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventDelta, Snapshot: &one}); err != nil {
		t.Fatal(err)
	}
	n2, _ := st.GetDeviceByTailnetID(ctx, "n2")
	if n2.Online {
		t.Errorf("vanished peer should be offline: %+v", n2)
	}
}

// TestTailnetWatchBackendNotRunning verifies a watch State event carrying a
// non-Running snapshot flips capabilities unavailable (same as poll).
func TestTailnetWatchBackendNotRunning(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "a", OS: "linux", IPv4: "100.64.0.1", Online: true},
	), nil)
	fw := &fakeWatcher{}
	svc, st, _ := newTailnetWatchTestService(t, ft, fw)
	ctx := context.Background()
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	stopped := &tailnet.Status{
		BackendState: "Stopped",
		Self:         tailnet.Node{ID: "self", HostName: "x99", IPv4: "100.64.0.101", IsSelf: true},
	}
	if err := svc.applyTailnetWatchEvent(ctx, tailnet.WatchEvent{Kind: tailnet.EventState, Snapshot: stopped}); err != nil {
		t.Fatal(err)
	}
	ts := svc.TailscaleStatus()
	// Same semantics as the poll: unavailable with the BackendState reason,
	// keeping the last successful summary fields (BackendState stays Running).
	if ts.Available || !strings.Contains(ts.Reason, "Stopped") {
		t.Errorf("status after Stopped watch event = %+v", ts)
	}
	self, err := st.GetSelfDevice(ctx, scanner.NetworkTailnet)
	if err == nil && self.Online {
		t.Errorf("self tailnet row should be offline when backend stops: %+v", self)
	}
	// Peer row is untouched (not mass-offlined by a Running -> Stopped state
	// transition; the periodic poll / next Running delta reconciles it).
	n1, _ := st.GetDeviceByTailnetID(ctx, "n1")
	if !n1.Online {
		t.Errorf("peer should not be mass-offlined on state change: %+v", n1)
	}
}

// TestTailnetWatchLoopReconnectAndBackoff drives tailnetWatchLoop with a
// watcher that fails twice, then streams one event, then ends, and verifies
// backoff grows, events are applied, and ctx cancel exits cleanly.
func TestTailnetWatchLoopReconnectAndBackoff(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "laptop", OS: "linux", IPv4: "100.64.0.5", Online: true},
	), nil)
	fw := &fakeWatcher{}
	svc, st, _ := newTailnetWatchTestService(t, ft, fw)
	ctx := context.Background()
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int32
	var mu sync.Mutex
	var times []time.Time
	eventSent := make(chan struct{}, 1)
	offline := &tailnet.Status{
		BackendState: tailnet.BackendStateRunning,
		Self:         tailnet.Node{ID: "self", HostName: "x99", IPv4: "100.64.0.101", Online: true, IsSelf: true},
		Peers: []tailnet.Node{
			{ID: "n1", HostName: "laptop", OS: "linux", IPv4: "100.64.0.5", Online: false},
		},
	}
	fw.set(func(wctx context.Context, onEvent func(tailnet.WatchEvent) error) error {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		n := calls.Add(1)
		switch n {
		case 1, 2:
			return errors.New("connection refused")
		case 3:
			// Deliver one event and keep the stream open until canceled.
			if err := onEvent(tailnet.WatchEvent{Kind: tailnet.EventDelta, Snapshot: offline}); err != nil {
				return err
			}
			select {
			case eventSent <- struct{}{}:
			default:
			}
			<-wctx.Done()
			return nil
		default:
			<-wctx.Done()
			return nil
		}
	})

	loopCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.tailnetWatchLoop(loopCtx)
	}()

	select {
	case <-eventSent:
	case <-time.After(3 * time.Second):
		t.Fatalf("watch loop did not connect after retries; calls=%d", calls.Load())
	}
	waitFor(t, 2*time.Second, func() bool {
		d, err := st.GetDeviceByTailnetID(ctx, "n1")
		return err == nil && !d.Online
	}, "device offline via watch loop")
	if !svc.TailnetWatchHealthy() {
		t.Error("watch should report healthy after receiving events")
	}

	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("tailnetWatchLoop did not exit on ctx cancel")
	}
	if svc.TailnetWatchHealthy() {
		t.Error("watch should not report healthy after exit")
	}

	// Two retries happened before the healthy stream: spacing between the
	// first three attempts must reflect the backoff (>= min, growing).
	mu.Lock()
	defer mu.Unlock()
	if len(times) < 3 {
		t.Fatalf("attempts = %d, want >= 3", len(times))
	}
	firstGap := times[1].Sub(times[0])
	secondGap := times[2].Sub(times[1])
	if firstGap < 3*time.Millisecond || secondGap < firstGap {
		t.Errorf("backoff gaps = %s, %s (want second >= first >= min)", firstGap, secondGap)
	}
}

// TestTailnetWatchLoopDisabledWhenNil verifies no watcher (LANTERN_TAILSCALE_WATCH=off)
// keeps polling-only behavior and TailnetWatchHealthy stays false.
func TestTailnetWatchLoopDisabledWhenNil(t *testing.T) {
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(
		tailnet.Node{ID: "n1", HostName: "a", OS: "linux", IPv4: "100.64.0.1", Online: true},
	), nil)
	svc, _, _ := newTailnetTestService(t, ft) // no TailnetWatch
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		svc.tailnetWatchLoop(ctx)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("nil watcher loop should return immediately")
	}
	if svc.TailnetWatchHealthy() {
		t.Error("watch healthy should be false without a watcher")
	}
	if err := svc.syncTailnet(context.Background()); err != nil {
		t.Fatalf("polling sync with watch disabled: %v", err)
	}
	d, err := svc.opts.Store.GetDeviceByTailnetID(context.Background(), "n1")
	if err != nil || !d.Online {
		t.Errorf("polling-only device = %+v err=%v", d, err)
	}
}
