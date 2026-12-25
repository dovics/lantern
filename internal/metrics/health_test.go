package metrics

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

func newTestMetrics(t *testing.T, mutate func(*Options)) (*Service, *store.Store, *notify.Center) {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/metrics-test.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	opts := Options{
		Store: st, Center: center, GatewayIP: "192.168.1.1",
		// Disable periodic loops by default in unit tests; tests drive rounds.
		HealthInterval: -1, DNSInterval: -1, SpeedInterval: -1, IPv6Interval: -1,
		HealthEndpoint: &fakeEndpoint{},
		DNSLookup:      fakeLookupOK,
		SpeedRunner:    fakeSpeedRunner{},
		IPv6Collector:  fakeV6Collector{},
	}
	if mutate != nil {
		mutate(&opts)
	}
	svc := New(opts)
	t.Cleanup(func() {
		svc.Stop()
	})
	return svc, st, center
}

// fakeEndpoint returns scripted outcomes per IP.
type fakeEndpoint struct {
	mu       sync.Mutex
	outcomes map[string]ProbeOutcome
	errs     map[string]error
	calls    map[string]int
}

func (f *fakeEndpoint) Probe(ctx context.Context, ip string, packets int) (ProbeOutcome, error) {
	return f.ProbeWithInfo(ctx, ip, packets, nil)
}

func (f *fakeEndpoint) ProbeWithInfo(ctx context.Context, ip string, packets int, _ *healthTargetInfo) (ProbeOutcome, error) {
	if f.outcomes == nil {
		return ProbeOutcome{Source: "icmp", Sent: packets, Lost: 0, RTTs: repeat(1.5, packets)}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[ip]++
	if err := f.errs[ip]; err != nil {
		return ProbeOutcome{}, err
	}
	if out, ok := f.outcomes[ip]; ok {
		return out, nil
	}
	return ProbeOutcome{Source: "icmp", Sent: packets, Lost: 0, RTTs: repeat(1.5, packets)}, nil
}

func repeat(v float64, n int) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = v
	}
	return out
}

func fakeLookupOK(ctx context.Context, resolver, domain string) ([]string, error) {
	return []string{"1.2.3.4", "5.6.7.8"}, nil
}

type fakeSpeedRunner struct {
	res SpeedResult
}

func (f fakeSpeedRunner) Run(ctx context.Context, url string, maxBytes int64, timeout time.Duration) SpeedResult {
	if f.res.OK || f.res.Error != "" || f.res.Bytes > 0 {
		return f.res
	}
	return SpeedResult{TS: time.Now().Unix(), Bytes: maxBytes, DurationMS: 500, TTFBMS: 20, Mbps: 80, OK: true}
}

type fakeV6Collector struct {
	snap IPv6Snapshot
}

func (f fakeV6Collector) Collect(ctx context.Context) IPv6Snapshot {
	if f.snap.Available || f.snap.CheckedAt > 0 {
		s := f.snap
		if s.CheckedAt == 0 {
			s.CheckedAt = time.Now().Unix()
		}
		return s
	}
	return IPv6Snapshot{Available: true, CheckedAt: time.Now().Unix(),
		Host:    IPv6Host{Addresses: []V6Address{}, GlobalIPs: []string{}, Listening: []V6Listener{}},
		Summary: IPv6Summary{ExposedRisk: "none"}}
}

func mustDevice(t *testing.T, st *store.Store, d scanner.Device) scanner.Device {
	t.Helper()
	out, err := st.UpsertDevice(context.Background(), d)
	if err != nil {
		t.Fatalf("upsert device: %v", err)
	}
	return out
}

func TestBuildHealthSampleStats(t *testing.T) {
	out := ProbeOutcome{Source: "icmp", Sent: 4, Lost: 1, RTTs: []float64{1.0, 2.0, 4.0}}
	s := buildHealthSample("192.168.1.1", 7, 1000, out)
	if s.Sent != 4 || s.Lost != 1 || s.Source != "icmp" {
		t.Fatalf("sample counters: %+v", s)
	}
	if *s.RTTMinMS != 1.0 || *s.RTTMaxMS != 4.0 {
		t.Errorf("min/max = %v/%v", *s.RTTMinMS, *s.RTTMaxMS)
	}
	if diff := *s.RTTAvgMS - (7.0 / 3.0); diff > 1e-9 || diff < -1e-9 {
		t.Errorf("avg = %v", *s.RTTAvgMS)
	}
	// Mean absolute deviation from avg 2.3333: (1.3333+0.3333+1.6667)/3 = 1.1111
	if diff := *s.JitterMS - 1.111111; diff > 1e-4 || diff < -1e-4 {
		t.Errorf("jitter = %v", *s.JitterMS)
	}
	// Full loss: no RTT pointers.
	full := buildHealthSample("192.168.1.1", 7, 1000, ProbeOutcome{Source: "icmp", Sent: 3, Lost: 3})
	if full.RTTAvgMS != nil || full.RTTMinMS != nil || full.RTTMaxMS != nil || full.JitterMS != nil {
		t.Errorf("full loss should have nil rtt: %+v", full)
	}
}

func TestHealthRoundStoresSamplesAndInvalidatesCache(t *testing.T) {
	fe := &fakeEndpoint{outcomes: map[string]ProbeOutcome{
		"192.168.1.1": {Source: "icmp", Sent: 3, Lost: 0, RTTs: []float64{1, 2, 3}},
		"192.168.1.34": {Source: "tcp", Sent: 1, Lost: 1},
	}}
	svc, st, center := newTestMetrics(t, func(o *Options) { o.HealthEndpoint = fe })
	ctx := context.Background()
	gw := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	nas := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.34", Type: scanner.TypeNAS, Online: true})
	if _, err := st.ReplaceHealthTargets(ctx, []int64{gw.ID, nas.ID}, 1); err != nil {
		t.Fatal(err)
	}
	events, cancel := center.Subscribe()
	defer cancel()

	svc.Health().runRound(ctx)
	var n int
	if err := st.DB().QueryRow(`SELECT COUNT(*) FROM health_samples`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("samples = %d, want 2", n)
	}
	// SSE metrics event kind=health.
	select {
	case ev := <-events:
		if ev.Type != notify.EventMetrics {
			t.Fatalf("event type = %q", ev.Type)
		}
		m, _ := ev.Payload.(map[string]any)
		if m["kind"] != "health" {
			t.Fatalf("metrics event payload = %v", ev.Payload)
		}
	default:
		t.Fatal("no metrics SSE event")
	}
	// Series for gateway by device id and by target_ip agree.
	ser, err := svc.Health().Series(ctx, "", &gw.ID, "6h")
	if err != nil {
		t.Fatal(err)
	}
	if len(ser.Points) != 1 || *ser.Points[0].RTTAvgMS != 2 || ser.Points[0].Source != "icmp" {
		t.Errorf("gateway series = %+v", ser.Points)
	}
	if ser.DeviceID == nil || *ser.DeviceID != gw.ID || ser.TargetIP != "192.168.1.1" {
		t.Errorf("series identity = %+v", ser)
	}
	ser2, err := svc.Health().Series(ctx, "192.168.1.34", nil, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if ser2.DeviceID == nil || *ser2.DeviceID != nas.ID {
		t.Errorf("series by IP did not resolve device: %+v", ser2)
	}
	if len(ser2.Points) != 1 || ser2.Points[0].LossPct != 100 || ser2.Points[0].RTTAvgMS != nil {
		t.Errorf("nas series point = %+v", ser2.Points)
	}
	if ser2.Summary.LossPct != 100 || ser2.Summary.Samples != 1 {
		t.Errorf("nas summary = %+v", ser2.Summary)
	}
	// Summary statuses: gateway ok, nas down.
	sum, err := svc.Health().Summary(ctx, "1h")
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[int64]string{}
	for _, tg := range sum.Targets {
		statuses[tg.DeviceID] = tg.Status
	}
	if statuses[gw.ID] != "ok" || statuses[nas.ID] != "down" {
		t.Errorf("statuses = %v", statuses)
	}

	// Device IP change updates health_targets.ip and new rounds sample the new IP.
	if _, _, err := st.RecordIP(ctx, nas.ID, "192.168.1.105", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	svc.Health().runRound(ctx)
	targets, _ := svc.Health().Targets(ctx)
	for _, tg := range targets.Targets {
		if tg.DeviceID == nas.ID && tg.IP != "192.168.1.105" {
			t.Errorf("target ip not refreshed: %+v", tg)
		}
	}
	// Deleting a device removes its target row.
	if err := st.DeleteDevice(ctx, nas.ID); err != nil {
		t.Fatal(err)
	}
	if cnt, _ := st.CountHealthTargets(ctx); cnt != 1 {
		t.Errorf("targets after delete = %d, want 1", cnt)
	}
}

func TestHealthGatewayAlertDedupAndRecovery(t *testing.T) {
	fe := &fakeEndpoint{outcomes: map[string]ProbeOutcome{}}
	svc, st, _ := newTestMetrics(t, func(o *Options) { o.HealthEndpoint = fe })
	ctx := context.Background()
	gw := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	if _, err := st.ReplaceHealthTargets(ctx, []int64{gw.ID}, 1); err != nil {
		t.Fatal(err)
	}
	down := ProbeOutcome{Source: "icmp", Sent: 3, Lost: 3}
	up := ProbeOutcome{Source: "icmp", Sent: 3, Lost: 0, RTTs: []float64{1, 1, 1}}
	base := time.Now().Add(-time.Hour)
	svc.now = func() time.Time { return base }
	// Rebuild health service with controlled clock: newHealthService captured
	// the original now; replace the clock function through the struct.
	svc.health.now = func() time.Time { return base }
	fe.outcomes["192.168.1.1"] = down
	countHealthNotifs := func() int {
		items, _, err := st.ListNotifications(ctx, 100)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, it := range items {
			if it.Kind == "health" {
				n++
			}
		}
		return n
	}
	// Two lost rounds: no notification yet.
	for i := 0; i < 2; i++ {
		base = base.Add(time.Minute)
		svc.health.runRound(ctx)
	}
	time.Sleep(50 * time.Millisecond)
	if n := countHealthNotifs(); n != 0 {
		t.Fatalf("notification before 3 consecutive losses: %d", n)
	}
	// Third lost round: one alert.
	base = base.Add(time.Minute)
	svc.health.runRound(ctx)
	time.Sleep(50 * time.Millisecond)
	if n := countHealthNotifs(); n != 1 {
		t.Fatalf("after 3 losses notifications = %d, want 1", n)
	}
	items, _, _ := st.ListNotifications(ctx, 10)
	if len(items) == 0 || items[0].Kind != "health" || !strings.Contains(items[0].Title, "网关 192.168.1.1 无法连通") {
		t.Fatalf("alert notification = %+v", items)
	}
	if !strings.Contains(items[0].Body, "丢包") || items[0].DeviceID == nil || *items[0].DeviceID != gw.ID {
		t.Errorf("alert body/device = %+v", items[0])
	}
	// Fourth lost round within cooldown: suppressed.
	base = base.Add(time.Minute)
	svc.health.runRound(ctx)
	time.Sleep(50 * time.Millisecond)
	if n := countHealthNotifs(); n != 1 {
		t.Fatalf("cooldown not enforced: %d", n)
	}
	// Recovery within cooldown: suppressed (shared cooldown key).
	fe.outcomes["192.168.1.1"] = up
	base = base.Add(time.Minute)
	svc.health.runRound(ctx)
	time.Sleep(50 * time.Millisecond)
	if n := countHealthNotifs(); n != 1 {
		t.Fatalf("recovery within cooldown should be suppressed: %d", n)
	}
	// After the cooldown a fresh 3-round outage alerts again, and recovery
	// after cooldown fires the recovery notice.
	fe.outcomes["192.168.1.1"] = down
	base = base.Add(HealthAlertCooldown + time.Minute)
	for i := 0; i < 3; i++ {
		svc.health.runRound(ctx)
		base = base.Add(time.Minute)
	}
	time.Sleep(50 * time.Millisecond)
	if n := countHealthNotifs(); n != 2 {
		t.Fatalf("after cooldown new alert: %d, want 2", n)
	}
	fe.outcomes["192.168.1.1"] = up
	base = base.Add(HealthAlertCooldown + time.Minute)
	svc.health.runRound(ctx)
	time.Sleep(50 * time.Millisecond)
	if n := countHealthNotifs(); n != 3 {
		t.Fatalf("recovery notification missing: %d, want 3", n)
	}
	items, _, _ = st.ListNotifications(ctx, 10)
	if !strings.Contains(items[0].Title, "已恢复") {
		t.Errorf("recovery title = %q", items[0].Title)
	}
}

func TestHealthEndpointFallbackToTCP(t *testing.T) {
	// ICMP unavailable -> TCP fallback records source="tcp" with 1 probe.
	fe := &fallbackEndpoint{}
	svc, st, _ := newTestMetrics(t, func(o *Options) { o.HealthEndpoint = fe })
	ctx := context.Background()
	gw := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true, Online: true})
	if _, err := st.ReplaceHealthTargets(ctx, []int64{gw.ID}, 1); err != nil {
		t.Fatal(err)
	}
	svc.Health().runRound(ctx)
	ser, err := svc.Health().Series(ctx, "192.168.1.1", nil, "6h")
	if err != nil {
		t.Fatal(err)
	}
	if len(ser.Points) != 1 || ser.Points[0].Source != "tcp" || *ser.Points[0].RTTAvgMS != 3.5 {
		t.Fatalf("tcp fallback series = %+v", ser.Points)
	}
}

type fallbackEndpoint struct{}

func (fallbackEndpoint) Probe(ctx context.Context, ip string, packets int) (ProbeOutcome, error) {
	return ProbeOutcome{Source: "tcp", Sent: 1, Lost: 0, RTTs: []float64{3.5}}, nil
}

func TestHealthEndpointSkipOnError(t *testing.T) {
	fe := &fakeEndpoint{outcomes: map[string]ProbeOutcome{}, errs: map[string]error{"192.168.1.1": errors.New("no probe")}}
	svc, st, _ := newTestMetrics(t, func(o *Options) { o.HealthEndpoint = fe })
	ctx := context.Background()
	gw := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true, Online: true})
	_, _ = st.ReplaceHealthTargets(ctx, []int64{gw.ID}, 1)
	svc.Health().runRound(ctx)
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM health_samples`).Scan(&n)
	if n != 0 {
		t.Fatalf("errored probe should be skipped, got %d samples", n)
	}
}

func TestDownsampleHealthAndPercentile(t *testing.T) {
	// 2000 samples -> <= 720 points.
	var samples []store.HealthSample
	for i := 0; i < 2000; i++ {
		avg := float64(i%100) + 1
		minV := avg - 0.5
		maxV := avg + 0.5
		jit := 0.2
		loss := 0.0
		if i%10 == 0 {
			loss = 10
		}
		samples = append(samples, store.HealthSample{
			TS: int64(1000 + i*60), Sent: 10, Lost: int(loss), RTTMinMS: &minV, RTTAvgMS: &avg, RTTMaxMS: &maxV, JitterMS: &jit, Source: "icmp",
		})
	}
	pts := downsampleHealth(samples)
	if len(pts) > maxSeriesPoints {
		t.Fatalf("downsampled points = %d, want <= %d", len(pts), maxSeriesPoints)
	}
	if len(pts) < 100 {
		t.Fatalf("downsampled too aggressively: %d", len(pts))
	}
	// Bucket aggregates: loss_pct is the mean within the bucket.
	step := (len(samples) + maxSeriesPoints - 1) / maxSeriesPoints
	nice := 1
	for _, n := range []int{2, 3, 4, 5, 6, 10, 12, 15, 20, 30, 60} {
		if n >= step {
			nice = n
			break
		}
	}
	if step > 1 && nice >= step {
		step = nice
	}
	chunk := samples[:step]
	wantLoss := 0.0
	for _, s := range chunk {
		wantLoss += s.LossPercent()
	}
	wantLoss /= float64(len(chunk))
	if pts[0].LossPct != wantLoss {
		t.Errorf("first bucket loss = %v, want %v", pts[0].LossPct, wantLoss)
	}
	// Small input is passed through unchanged (one point per sample).
	small := downsampleHealth(samples[:10])
	if len(small) != 10 {
		t.Fatalf("small downsample = %d, want 10", len(small))
	}
	// Percentile nearest-rank.
	vals := []float64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	if p := percentile(vals, 0.95); p != 10 {
		t.Errorf("p95 = %v, want 10", p)
	}
	if p := percentile(vals, 0.5); p != 5 {
		t.Errorf("p50 = %v, want 5", p)
	}
}

func TestSummarizeHealthAndStatus(t *testing.T) {
	mk := func(avg, min, max float64, sent, lost int, ts int64) store.HealthSample {
		return store.HealthSample{TS: ts, Sent: sent, Lost: lost, RTTMinMS: &min, RTTAvgMS: &avg, RTTMaxMS: &max}
	}
	samples := []store.HealthSample{
		mk(10, 8, 12, 3, 0, 100),
		mk(20, 15, 30, 3, 0, 160),
		mk(30, 20, 50, 3, 1, 220),
	}
	sum := summarizeHealth(samples)
	if sum.Samples != 3 || sum.LastTS != 220 {
		t.Errorf("summary identity: %+v", sum)
	}
	if *sum.AvgMS != 20 || *sum.MinMS != 8 || *sum.MaxMS != 50 || *sum.P95MS != 30 {
		t.Errorf("summary rtt: %+v", sum)
	}
	// loss: 1 lost of 9 sent = 11.11%
	if diff := sum.LossPct - 100.0/9.0; diff > 0.01 || diff < -0.01 {
		t.Errorf("loss = %v", sum.LossPct)
	}
	// Status rules.
	lastOK := mk(30, 20, 50, 3, 0, 220)
	lastFullLoss := store.HealthSample{TS: 230, Sent: 3, Lost: 3}
	if got := healthStatus(lastOK, sum); got != "warn" {
		t.Errorf("loss>0 => %q, want warn", got)
	}
	if got := healthStatus(lastFullLoss, sum); got != "down" {
		t.Errorf("last full loss => %q, want down", got)
	}
	noLoss := summarizeHealth([]store.HealthSample{mk(10, 8, 12, 3, 0, 100)})
	if got := healthStatus(mk(10, 8, 12, 3, 0, 100), noLoss); got != "ok" {
		t.Errorf("clean => %q, want ok", got)
	}
	highAvg := summarizeHealth([]store.HealthSample{mk(150, 120, 180, 3, 0, 100)})
	if got := healthStatus(mk(150, 120, 180, 3, 0, 100), highAvg); got != "warn" {
		t.Errorf("avg>100ms => %q, want warn", got)
	}
	halfLoss := summarizeHealth([]store.HealthSample{mk(10, 8, 12, 4, 2, 100)})
	if got := healthStatus(mk(10, 8, 12, 4, 0, 100), halfLoss); got != "down" {
		t.Errorf("loss>=50%% => %q, want down", got)
	}
	empty := summarizeHealth(nil)
	if empty.Samples != 0 || empty.AvgMS != nil {
		t.Errorf("empty summary = %+v", empty)
	}
}

func TestHealthTargetsValidationAndReplace(t *testing.T) {
	svc, st, center := newTestMetrics(t, nil)
	ctx := context.Background()
	gw := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	pc := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.16", Type: scanner.TypeComputer, Online: true})
	nas := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:03", IP: "192.168.1.17", Type: scanner.TypeNAS, Online: true})
	tn, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{Network: scanner.NetworkTailnet, TailnetID: "n1", IP: "100.64.0.9", Hostname: "laptop"})
	if err != nil {
		t.Fatal(err)
	}

	// Gateway is auto-included even if not listed.
	ids, _, err := svc.Health().ValidateTargetSelection(ctx, []int64{pc.ID, pc.ID})
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if len(ids) != 2 || ids[0] != gw.ID || ids[1] != pc.ID {
		t.Fatalf("validated ids = %v (gw=%d pc=%d)", ids, gw.ID, pc.ID)
	}
	// Tailnet device rejected.
	if _, _, err := svc.Health().ValidateTargetSelection(ctx, []int64{pc.ID, tn.ID}); err == nil || !strings.Contains(err.Error(), "tailnet") {
		t.Errorf("tailnet rejection err = %v", err)
	}
	// Nonexistent device rejected.
	if _, _, err := svc.Health().ValidateTargetSelection(ctx, []int64{9999}); err == nil {
		t.Errorf("missing device should be rejected")
	}
	// Over the limit (set max 2: gateway + 2 others = 3 > 2).
	small, st2, _ := newTestMetrics(t, func(o *Options) { o.HealthMaxTargets = 2 })
	gw2 := mustDevice(t, st2, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true})
	a := mustDevice(t, st2, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.16"})
	b := mustDevice(t, st2, scanner.Device{MAC: "aa:bb:cc:00:00:03", IP: "192.168.1.17"})
	_, maxT, err := small.Health().ValidateTargetSelection(ctx, []int64{a.ID, b.ID})
	if err == nil || maxT != 2 || !strings.Contains(err.Error(), "最多 2 个") {
		t.Errorf("over-limit err=%v max=%d", err, maxT)
	}
	_ = gw2

	events, cancel := center.Subscribe()
	defer cancel()
	resp, err := svc.Health().SetTargets(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Targets) != 2 || resp.Targets[0].DeviceID != gw.ID || !resp.Targets[0].IsGateway || resp.MaxTargets != 8 || resp.IntervalSec != 0 {
		t.Errorf("targets response = %+v", resp)
	}
	select {
	case ev := <-events:
		if ev.Type != notify.EventMetrics {
			t.Errorf("event type = %q", ev.Type)
		}
	default:
		t.Errorf("SetTargets should broadcast metrics event")
	}
	// Replacing removes old rows (gateway stays included via Validate).
	ids2, _, _ := svc.Health().ValidateTargetSelection(ctx, []int64{nas.ID})
	if _, err := svc.Health().SetTargets(ctx, ids2); err != nil {
		t.Fatal(err)
	}
	resp, _ = svc.Health().Targets(ctx)
	if len(resp.Targets) != 2 || resp.Targets[1].DeviceID != nas.ID {
		t.Errorf("after replace targets = %+v", resp.Targets)
	}
}

func TestEnsureTargetsInitializesWhenEmpty(t *testing.T) {
	svc, st, _ := newTestMetrics(t, nil)
	ctx := context.Background()
	mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.16", Type: scanner.TypeComputer, Online: true, LastSeen: 10})
	mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:03", IP: "192.168.1.17", Type: scanner.TypePhone, Online: true, LastSeen: 99})
	if err := svc.Health().ensureTargets(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := st.ListHealthTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("initial targets = %+v, want gateway + 1 computer", rows)
	}
	if !rows[0].IsGateway || rows[0].IP != "192.168.1.1" {
		t.Errorf("first target should be gateway: %+v", rows[0])
	}
	// Second call is a no-op, even after the user changes the set.
	if _, err := svc.Health().SetTargets(ctx, []int64{rows[0].DeviceID}); err != nil {
		t.Fatal(err)
	}
	if err := svc.Health().ensureTargets(ctx); err != nil {
		t.Fatal(err)
	}
	rows2, _ := st.ListHealthTargets(ctx)
	if len(rows2) != 1 {
		t.Errorf("ensureTargets must not overwrite existing targets: %+v", rows2)
	}
}

func TestHealthSeriesJSONShape(t *testing.T) {
	svc, st, _ := newTestMetrics(t, nil)
	ctx := context.Background()
	gw := mustDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true})
	_, _ = st.ReplaceHealthTargets(ctx, []int64{gw.ID}, 1)
	if _, err := st.ReplaceHealthTargets(ctx, []int64{gw.ID}, 1); err != nil {
		t.Fatal(err)
	}
	// Persist one full-loss and one good sample for the gateway.
	devID := gw.ID
	now := time.Now().Unix()
	avg := 1.25
	if err := st.InsertHealthSample(ctx, store.HealthSample{TargetIP: "192.168.1.1", DeviceID: &devID, TS: now - 60, Sent: 3, Lost: 0, RTTAvgMS: &avg, RTTMinMS: &avg, RTTMaxMS: &avg, Source: "icmp"}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertHealthSample(ctx, store.HealthSample{TargetIP: "192.168.1.1", DeviceID: &devID, TS: now - 30, Sent: 3, Lost: 3, Source: "icmp"}); err != nil {
		t.Fatal(err)
	}
	ser, err := svc.Health().Series(ctx, "192.168.1.1", nil, "6h")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(ser)
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	for _, k := range []string{"target_ip", "device_id", "range", "from", "to", "interval_sec", "points", "summary"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("series JSON missing %q", k)
		}
	}
	pt, _ := raw["points"].([]any)
	if len(pt) != 2 {
		t.Fatalf("points = %v", raw["points"])
	}
	first := pt[0].(map[string]any)
	for _, k := range []string{"ts", "rtt_avg_ms", "rtt_min_ms", "rtt_max_ms", "jitter_ms", "loss_pct", "source"} {
		if _, ok := first[k]; !ok {
			t.Errorf("point JSON missing %q: %v", k, first)
		}
	}
	sum := raw["summary"].(map[string]any)
	for _, k := range []string{"avg_ms", "min_ms", "max_ms", "p95_ms", "loss_pct", "samples", "last_ts"} {
		if _, ok := sum[k]; !ok {
			t.Errorf("summary JSON missing %q", k)
		}
	}
	// Summary status now "down" because the latest sample is fully lost.
	summ, err := svc.Health().Summary(ctx, "1h")
	if err != nil {
		t.Fatal(err)
	}
	if len(summ.Targets) != 1 || summ.Targets[0].Status != "down" || summ.Targets[0].LastLossPct != 100 {
		t.Errorf("summary = %+v", summ.Targets)
	}
}

func TestParseRangeHealth(t *testing.T) {
	if name, d, ok := ParseRange("", "6h", "1h", "6h", "24h", "7d"); !ok || name != "6h" || d != 6*time.Hour {
		t.Errorf("default: %s %s %v", name, d, ok)
	}
	if _, _, ok := ParseRange("2h", "6h", "1h", "6h", "24h", "7d"); ok {
		t.Errorf("2h should be invalid")
	}
	if name, d, ok := ParseRange("24h", "6h", "1h", "6h", "24h", "7d"); !ok || name != "24h" || d != 24*time.Hour {
		t.Errorf("24h: %s %s %v", name, d, ok)
	}
	if _, _, ok := ParseRange("30d", "7d", "1d", "7d", "30d"); !ok {
		t.Errorf("30d should be allowed when listed")
	}
}

func TestProbingEndpointTCPFallbackAgainstLocalListener(t *testing.T) {
	// A local TCP listener on 127.0.0.1:port acts as the target's open port;
	// probeTCP should report source="tcp" and a small RTT.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	ep := &probingEndpoint{PacketTimeout: time.Second, TCPTimeout: 500 * time.Millisecond}
	out, err := ep.probeTCP(context.Background(), healthTargetInfo{IP: "127.0.0.1", OpenPorts: []int{port}})
	if err != nil {
		t.Fatal(err)
	}
	if out.Source != "tcp" || out.Sent != 1 || out.Lost != 0 || len(out.RTTs) != 1 || out.RTTs[0] < 0 {
		t.Fatalf("tcp probe outcome = %+v", out)
	}
	// Closed port -> full loss, not an error.
	closed := &probingEndpoint{PacketTimeout: time.Second, TCPTimeout: 100 * time.Millisecond, TCPPorts: []int{1}}
	out, err = closed.probeTCP(context.Background(), healthTargetInfo{IP: "127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Source != "tcp" || out.Sent != 1 || out.Lost != 1 {
		t.Fatalf("closed tcp probe = %+v", out)
	}
	// pickFallbackPorts prefers device open ports, capped at 3.
	ports := pickFallbackPorts([]int{22, 80, 443, 3389}, []int{80, 443, 22, 445, 62078})
	if len(ports) != 3 || ports[0] != 22 || ports[1] != 80 || ports[2] != 443 {
		t.Errorf("fallback ports = %v", ports)
	}
	if got := pickFallbackPorts(nil, []int{80, 443}); len(got) != 2 {
		t.Errorf("default fallback ports = %v", got)
	}
}
