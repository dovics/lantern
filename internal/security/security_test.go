package security

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock() *fakeClock { return &fakeClock{t: time.Unix(1798300000, 0)} }
func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type secEnv struct {
	svc    *Service
	st     *store.Store
	center *notify.Center
	clock  *fakeClock
}

func newSecEnv(t *testing.T, mutate func(*Options)) *secEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "sec.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	clock := newClock()
	opts := Options{
		Store: st, Center: center, Now: clock.Now,
		GatewayIP: "192.168.1.1", SelfIP: "192.168.1.59", SelfMAC: "aa:bb:cc:dd:ee:20",
		LocalIPs:      []string{"192.168.1.59"},
		ExposureDelay: 0, ProcNetDir: t.TempDir(),
	}
	if mutate != nil {
		mutate(&opts)
	}
	svc := New(opts)
	t.Cleanup(svc.Stop)
	return &secEnv{svc: svc, st: st, center: center, clock: clock}
}

func (e *secEnv) events(t *testing.T, kind string) []store.SecurityEvent {
	t.Helper()
	evs, err := e.st.ListSecurityEvents(context.Background(), store.SecurityEventFilter{Kind: kind, Limit: 100})
	if err != nil {
		t.Fatalf("list events: %v", err)
	}
	return evs
}

func TestIPConflictDetectionWindowAndCooldown(t *testing.T) {
	e := newSecEnv(t, nil)
	const ip = "192.168.1.89"
	const macA = "00:fa:00:00:00:02"
	const macB = "aa:bb:cc:dd:ee:37"

	// Repeated sightings of the same MAC on one IP must never alert.
	for i := 0; i < 6; i++ {
		e.svc.ObserveIPMAC(ip, macA, "neighbor")
		e.svc.ObserveIPMAC(ip, macA, "neighbor")
	}
	if evs := e.events(t, KindIPConflict); len(evs) != 0 {
		t.Fatalf("same-MAC observations raised conflict: %+v", evs)
	}

	// A single stray sighting of another MAC is not a conflict (min seen 2).
	e.svc.ObserveIPMAC(ip, macB, "neighbor")
	if evs := e.events(t, KindIPConflict); len(evs) != 0 {
		t.Fatalf("single stray MAC raised conflict: %+v", evs)
	}

	// Second sighting of macB within the window -> ip_conflict (medium).
	e.svc.ObserveIPMAC(ip, macB, "neighbor")
	evs := e.events(t, KindIPConflict)
	if len(evs) != 1 {
		t.Fatalf("conflict events = %d, want 1", len(evs))
	}
	ev := evs[0]
	if ev.Severity != SeverityMedium || ev.IP != ip {
		t.Errorf("event = %+v", ev)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(ev.Meta), &meta); err != nil {
		t.Fatalf("meta not JSON: %v", err)
	}
	if meta["ip"] != ip {
		t.Errorf("meta = %v", meta)
	}
	if !strings.Contains(ev.Detail, macA) || !strings.Contains(ev.Detail, macB) {
		t.Errorf("detail missing MACs: %s", ev.Detail)
	}
	// The in-app notification with kind=security was created.
	notifs, _, _ := e.st.ListNotifications(context.Background(), 10)
	if len(notifs) != 1 || notifs[0].Kind != "security" || !strings.Contains(notifs[0].Title, ip) {
		t.Errorf("notifications = %+v", notifs)
	}

	// Within cooldown the same IP+MAC pair does not alert again.
	for i := 0; i < 3; i++ {
		e.svc.ObserveIPMAC(ip, macB, "neighbor")
		e.svc.ObserveIPMAC(ip, macA, "neighbor")
	}
	if evs := e.events(t, KindIPConflict); len(evs) != 1 {
		t.Fatalf("cooldown failed: %d events", len(evs))
	}

	// Advance the window: MACs expire; seeing only macB afterwards is no
	// conflict even after the cooldown passes.
	e.clock.Advance(11 * time.Minute)
	e.svc.ObserveIPMAC(ip, macB, "neighbor")
	e.svc.ObserveIPMAC(ip, macB, "neighbor")
	if evs := e.events(t, KindIPConflict); len(evs) != 1 {
		t.Fatalf("stale MAC in window caused conflict: %d events", len(evs))
	}

	// After the 30 minute cooldown, an active conflict alerts again.
	e.clock.Advance(20 * time.Minute)
	e.svc.ObserveIPMAC(ip, macA, "neighbor")
	e.svc.ObserveIPMAC(ip, macA, "neighbor")
	e.svc.ObserveIPMAC(ip, macB, "neighbor")
	e.svc.ObserveIPMAC(ip, macB, "neighbor")
	if evs := e.events(t, KindIPConflict); len(evs) != 2 {
		t.Fatalf("post-cooldown conflict = %d events, want 2", len(evs))
	}
}

func TestObserveNeighborsFeedsAndBroadcasts(t *testing.T) {
	e := newSecEnv(t, nil)
	ch, cancel := e.center.Subscribe()
	defer cancel()
	entries := []scanner.NeighborEntry{
		{IP: "192.168.1.1", MAC: "00:e0:fc:00:00:01", State: "REACHABLE"},
		{IP: "192.168.1.89", MAC: "00:fa:00:00:00:02", State: "REACHABLE"},
		{IP: "192.168.1.89", MAC: "aa:bb:cc:dd:ee:37", State: "STALE"},
		{IP: "192.168.1.92", MAC: "aa:bb:cc:dd:ee:37", State: "REACHABLE"},
		{IP: "192.168.1.93", MAC: "aa:bb:cc:dd:ee:37", State: "REACHABLE"},
		// Invalid rows are ignored.
		{IP: "192.168.1.128", MAC: "00:00:00:00:00:00", State: "INCOMPLETE"},
		{IP: "192.168.1.127", MAC: "ff:ff:ff:ff:ff:ff", State: "REACHABLE"},
		{IP: "224.0.0.1", MAC: "01:00:5e:00:00:01", State: "REACHABLE"},
		// Self is ignored.
		{IP: "192.168.1.59", MAC: "aa:bb:cc:dd:ee:20", State: "REACHABLE"},
	}
	// Two snapshots so each conflict MAC is seen twice.
	e.svc.ObserveNeighbors(entries)
	e.svc.ObserveNeighbors(entries)
	evs := e.events(t, KindIPConflict)
	if len(evs) != 1 {
		t.Fatalf("conflict events = %d, want 1: %+v", len(evs), evs)
	}
	// SSE: a notification event (kind=security) and a security event are
	// broadcast.
	sawSecurity, sawNotification := false, false
	for len(ch) > 0 {
		ev := <-ch
		switch ev.Type {
		case notify.EventSecurity:
			sawSecurity = true
			p, ok := ev.Payload.(map[string]any)
			if !ok || p["kind"] != KindIPConflict || p["severity"] != SeverityMedium || p["ip"] != "192.168.1.89" {
				t.Errorf("payload = %+v", ev.Payload)
			}
			if _, has := p["title"]; !has {
				t.Errorf("security payload missing title: %+v", p)
			}
			if _, has := p["at"]; !has {
				t.Errorf("security payload missing at: %+v", p)
			}
		case notify.EventNotification:
			sawNotification = true
		}
	}
	if !sawSecurity || !sawNotification {
		t.Fatalf("sse security=%v notification=%v", sawSecurity, sawNotification)
	}
	// No conflict for gateway IP; it only got its baseline recorded.
	if evs := e.events(t, KindGatewayMACChanged); len(evs) != 0 {
		t.Errorf("unexpected gateway change: %+v", evs)
	}
}

func TestGatewayMACBaselineChangeAndAccept(t *testing.T) {
	e := newSecEnv(t, nil)
	ctx := context.Background()
	const gwIP = "192.168.1.1"
	const oldMAC = "00:e0:fc:00:00:01"
	const newMAC = "de:ad:be:ef:00:01"

	// First gateway observation writes the baseline silently.
	e.svc.ObserveIPMAC(gwIP, oldMAC, "neighbor")
	if evs := e.events(t, KindGatewayMACChanged); len(evs) != 0 {
		t.Fatalf("baseline write must not alert: %+v", evs)
	}
	st, err := e.svc.Status(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Gateway.BaselineMAC != oldMAC || st.Gateway.MAC != oldMAC || !st.Gateway.MACMatches || st.Gateway.BaselineAt == 0 {
		t.Errorf("gateway status after baseline = %+v", st.Gateway)
	}
	if st.Risk != RiskNone || !st.OK {
		t.Errorf("fresh status risk = %s ok=%v", st.Risk, st.OK)
	}
	// Baseline persisted to settings.
	if v, ok, _ := e.st.GetSetting(ctx, SettingGatewayMAC); !ok || v != oldMAC {
		t.Errorf("persisted baseline = %q ok=%v", v, ok)
	}

	// MAC change -> high-severity gateway_mac_changed event + notification.
	e.clock.Advance(time.Minute)
	e.svc.ObserveIPMAC(gwIP, newMAC, "neighbor")
	evs := e.events(t, KindGatewayMACChanged)
	if len(evs) != 1 {
		t.Fatalf("gateway change events = %d, want 1", len(evs))
	}
	if evs[0].Severity != SeverityHigh || evs[0].IP != gwIP || evs[0].MAC != newMAC {
		t.Errorf("event = %+v", evs[0])
	}
	if !strings.Contains(evs[0].Detail, oldMAC) || !strings.Contains(evs[0].Detail, newMAC) {
		t.Errorf("detail missing old/new MAC: %s", evs[0].Detail)
	}
	st, _ = e.svc.Status(ctx)
	if st.Gateway.MACMatches || st.Risk != RiskHigh || st.OK || st.UnackedHigh != 1 {
		t.Errorf("status after change = %+v", st)
	}
	// Repeated observations within cooldown do not spam.
	e.svc.ObserveIPMAC(gwIP, newMAC, "neighbor")
	if evs := e.events(t, KindGatewayMACChanged); len(evs) != 1 {
		t.Errorf("cooldown failed: %d events", len(evs))
	}

	// Accept the new gateway MAC: baseline updates, info event recorded,
	// outstanding gateway_mac_changed acknowledged, risk returns to none.
	st, err = e.svc.AcceptGateway(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Gateway.BaselineMAC != newMAC || st.Gateway.MAC != newMAC || !st.Gateway.MACMatches {
		t.Errorf("gateway after accept = %+v", st.Gateway)
	}
	if st.Risk != RiskNone || !st.OK || st.UnackedHigh != 0 {
		t.Errorf("status after accept = %+v", st)
	}
	acc := e.events(t, KindAcceptedGateway)
	if len(acc) != 1 || acc[0].Severity != SeverityInfo {
		t.Errorf("accepted events = %+v", acc)
	}
	if v, _, _ := e.st.GetSetting(ctx, SettingGatewayMAC); v != newMAC {
		t.Errorf("persisted baseline after accept = %q", v)
	}
	// The original high event is now acked.
	chg := e.events(t, KindGatewayMACChanged)
	if len(chg) != 1 || chg[0].AckedAt == nil {
		t.Errorf("gateway_mac_changed not acked: %+v", chg)
	}
	// A future change (after accept reset the cooldown) alerts again with the
	// new baseline.
	e.clock.Advance(time.Minute)
	e.svc.ObserveIPMAC(gwIP, oldMAC, "neighbor")
	chg = e.events(t, KindGatewayMACChanged)
	if len(chg) != 2 {
		t.Fatalf("future change not detected: %d", len(chg))
	}
}

func TestGatewayBaselinePersistsAcrossRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "persist.db")
	st, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	clock := newClock()
	svc := New(Options{Store: st, Now: clock.Now, GatewayIP: "192.168.1.1", LocalIPs: []string{}})
	svc.ObserveIPMAC("192.168.1.1", "00:e0:fc:00:00:01", "neighbor")
	svc.Stop()
	_ = st.Close()

	st2, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	svc2 := New(Options{Store: st2, Now: clock.Now, GatewayIP: "192.168.1.1", LocalIPs: []string{}})
	defer svc2.Stop()
	if err := svc2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	stt, _ := svc2.Status(context.Background())
	if stt.Gateway.BaselineMAC != "00:e0:fc:00:00:01" || stt.Gateway.BaselineAt == 0 {
		t.Errorf("baseline not loaded after restart: %+v", stt.Gateway)
	}
}

func TestRogueRouterDetection(t *testing.T) {
	e := newSecEnv(t, nil)
	// Establish the real gateway baseline first.
	e.svc.ObserveIPMAC("192.168.1.1", "00:e0:fc:00:00:01", "neighbor")
	e.svc.ObserveNeighbors([]scanner.NeighborEntry{
		// The real gateway with router flag: not rogue.
		{IP: "192.168.1.1", MAC: "00:e0:fc:00:00:01", State: "REACHABLE", IsRouter: true},
		// A non-gateway neighbor with NTF_ROUTER: rogue_router (medium).
		{IP: "192.168.1.17", MAC: "aa:bb:cc:dd:ee:03", State: "REACHABLE", IsRouter: true},
		// Ordinary neighbor: ignored.
		{IP: "192.168.1.18", MAC: "aa:bb:cc:dd:ee:04", State: "REACHABLE"},
	})
	evs := e.events(t, KindRogueRouter)
	if len(evs) != 1 {
		t.Fatalf("rogue_router events = %d, want 1: %+v", len(evs), evs)
	}
	if evs[0].IP != "192.168.1.17" || evs[0].MAC != "aa:bb:cc:dd:ee:03" || evs[0].Severity != SeverityMedium {
		t.Errorf("rogue event = %+v", evs[0])
	}
	// Cooldown per MAC: 30 minutes.
	e.svc.ObserveNeighbors([]scanner.NeighborEntry{{IP: "192.168.1.17", MAC: "aa:bb:cc:dd:ee:03", State: "REACHABLE", IsRouter: true}})
	if evs := e.events(t, KindRogueRouter); len(evs) != 1 {
		t.Errorf("cooldown failed: %d", len(evs))
	}
	e.clock.Advance(31 * time.Minute)
	e.svc.ObserveNeighbors([]scanner.NeighborEntry{{IP: "192.168.1.17", MAC: "aa:bb:cc:dd:ee:03", State: "REACHABLE", IsRouter: true}})
	if evs := e.events(t, KindRogueRouter); len(evs) != 2 {
		t.Errorf("post-cooldown rogue = %d, want 2", len(evs))
	}
	// Status risk: medium from unacked rogue_router; ack drops it to none.
	st, _ := e.svc.Status(context.Background())
	if st.Risk != RiskMedium || !st.OK || st.UnackedHigh != 0 {
		t.Errorf("status with rogue = %+v", st)
	}
	if _, err := e.svc.AckAll(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, _ = e.svc.Status(context.Background())
	if st.Risk != RiskNone {
		t.Errorf("risk after ack-all = %s", st.Risk)
	}
}

func TestMultiIPAndARPAnomaly(t *testing.T) {
	e := newSecEnv(t, nil)
	const mac = "aa:bb:cc:dd:ee:10"
	// A MAC on 3 IPs is normal (no multi_ip; threshold > 3).
	for _, ip := range []string{"192.168.1.46", "192.168.1.47", "192.168.1.49"} {
		e.svc.ObserveIPMAC(ip, mac, "neighbor")
	}
	if evs := e.events(t, KindMultiIP); len(evs) != 0 {
		t.Fatalf("3 IPs should not record multi_ip: %+v", evs)
	}
	// 4 IPs -> multi_ip info (not an alert).
	e.svc.ObserveIPMAC("192.168.1.53", mac, "neighbor")
	evs := e.events(t, KindMultiIP)
	if len(evs) != 1 || evs[0].Severity != SeverityInfo {
		t.Fatalf("multi_ip = %+v", evs)
	}
	// Info events never notify the notification center.
	if notifs, _, _ := e.st.ListNotifications(context.Background(), 10); len(notifs) != 0 {
		t.Errorf("info event created notification: %+v", notifs)
	}
	// 6 IPs (> 3+2) -> arp_anomaly low.
	e.svc.ObserveIPMAC("192.168.1.54", mac, "neighbor")
	e.svc.ObserveIPMAC("192.168.1.56", mac, "neighbor")
	anom := e.events(t, KindARPAnomaly)
	if len(anom) != 1 || anom[0].Severity != SeverityLow {
		t.Fatalf("arp_anomaly = %+v", anom)
	}
	// A low event makes status risk low.
	st, _ := e.svc.Status(context.Background())
	if st.Risk != RiskLow || !st.OK {
		t.Errorf("status = %+v", st)
	}
}

func TestEventsQueryFiltersAndCounts(t *testing.T) {
	e := newSecEnv(t, nil)
	ctx := context.Background()
	now := e.clock.Now().Unix()
	seed := []store.SecurityEvent{
		{TS: now - 60, Kind: KindIPConflict, Severity: SeverityMedium, IP: "192.168.1.89", Detail: "d1", Meta: `{"ip":"192.168.1.89"}`},
		{TS: now - 120, Kind: KindGatewayMACChanged, Severity: SeverityHigh, IP: "192.168.1.1", Detail: "d2"},
		{TS: now - 3*3600, Kind: KindRogueRouter, Severity: SeverityMedium, IP: "192.168.1.17", Detail: "d3"},
		{TS: now - 40*3600, Kind: KindMultiIP, Severity: SeverityInfo, IP: "192.168.1.45", Detail: "old"},
	}
	for _, s := range seed {
		if _, err := e.st.InsertSecurityEvent(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	resp, err := e.svc.Events(ctx, time.Hour, "", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Count != 2 || resp.Events[0].Kind != KindIPConflict {
		t.Fatalf("1h events = %+v", resp)
	}
	if resp.ByKind[KindIPConflict] != 1 || resp.BySeverity[SeverityMedium] != 1 || resp.BySeverity[SeverityHigh] != 1 {
		t.Errorf("counts = %+v / %+v", resp.ByKind, resp.BySeverity)
	}
	if len(resp.Events[0].Meta) == 0 || string(resp.Events[0].Meta) != `{"ip":"192.168.1.89"}` {
		t.Errorf("meta = %s", resp.Events[0].Meta)
	}
	resp, _ = e.svc.Events(ctx, 24*time.Hour, KindRogueRouter, SeverityMedium, 100)
	if resp.Count != 1 || resp.Events[0].Kind != KindRogueRouter {
		t.Errorf("filtered = %+v", resp)
	}
	// 30d includes the old info event; limit caps rows but counts cover all.
	resp, _ = e.svc.Events(ctx, 30*24*time.Hour, "", "", 1)
	if resp.Count != 1 || resp.ByKind[KindMultiIP] != 1 || resp.From != now-int64(30*24*3600) {
		t.Errorf("limited = %+v", resp)
	}
}

func TestStartSeedsGatewayFromNeighbors(t *testing.T) {
	e := newSecEnv(t, func(o *Options) {
		o.ReadNeighbors = func() ([]scanner.NeighborEntry, error) {
			return []scanner.NeighborEntry{
				{IP: "192.168.1.1", MAC: "00:e0:fc:00:00:01", State: "REACHABLE", Device: "enp7s0"},
				{IP: "192.168.1.89", MAC: "00:fa:00:00:00:02", State: "REACHABLE", Device: "enp7s0"},
			}, nil
		}
	})
	if err := e.svc.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, err := e.svc.Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if st.Gateway.IP != "192.168.1.1" || st.Gateway.MAC != "00:e0:fc:00:00:01" ||
		st.Gateway.BaselineMAC != "00:e0:fc:00:00:01" || !st.Gateway.MACMatches {
		t.Errorf("gateway = %+v", st.Gateway)
	}
	if st.Risk != RiskNone || !st.OK || st.LastCheckAt != e.clock.Now().Unix() {
		t.Errorf("status = %+v", st)
	}
	// Normal neighbor data raises no events.
	resp, _ := e.svc.Events(context.Background(), 24*time.Hour, "", "", 100)
	if resp.Count != 0 {
		t.Errorf("unexpected events from normal neighbors: %+v", resp.Events)
	}
}
