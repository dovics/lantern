package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/metrics"
	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
)

// fakeMetricsEndpoint scripts health outcomes.
type fakeMetricsEndpoint struct {
	mu   sync.Mutex
	down map[string]bool
}

func (f *fakeMetricsEndpoint) Probe(ctx context.Context, ip string, packets int) (metrics.ProbeOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down[ip] {
		return metrics.ProbeOutcome{Source: "icmp", Sent: packets, Lost: packets}, nil
	}
	rtts := make([]float64, packets)
	for i := range rtts {
		rtts[i] = 1.25
	}
	return metrics.ProbeOutcome{Source: "icmp", Sent: packets, Lost: 0, RTTs: rtts}, nil
}

func newMetricsTestServer(t *testing.T, mutate func(*metrics.Options)) (*Server, *store.Store, *metrics.Service) {
	t.Helper()
	st, err := store.Open(t.TempDir() + "/api-metrics.db")
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	mo := metrics.Options{
		Store: st, Center: center, GatewayIP: "192.168.1.1",
		HealthInterval: -1, DNSInterval: -1, SpeedInterval: -1, IPv6Interval: -1,
		HealthEndpoint: &fakeMetricsEndpoint{},
		DNSLookup: func(ctx context.Context, resolver, domain string) ([]string, error) {
			return []string{"1.2.3.4", "5.6.7.8"}, nil
		},
		SpeedRunner: speedRunnerFunc(func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) metrics.SpeedResult {
			return metrics.SpeedResult{TS: time.Now().Unix(), Bytes: maxBytes, DurationMS: 400, TTFBMS: 12, Mbps: 77.7, OK: true}
		}),
		IPv6Collector: staticV6{},
	}
	if mutate != nil {
		mutate(&mo)
	}
	ms := metrics.New(mo)
	t.Cleanup(func() { ms.Stop() })
	srv, err := New(Options{AuthDisabled: true, Store: st, Center: center, Metrics: ms})
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return srv, st, ms
}

type speedRunnerFunc func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) metrics.SpeedResult

func (f speedRunnerFunc) Run(ctx context.Context, url string, maxBytes int64, timeout time.Duration) metrics.SpeedResult {
	return f(ctx, url, maxBytes, timeout)
}

type staticV6 struct{}

func (staticV6) Collect(ctx context.Context) metrics.IPv6Snapshot {
	return metrics.IPv6Snapshot{
		Available: true,
		Host: metrics.IPv6Host{
			GlobalAvailable:      false,
			Addresses:            []metrics.V6Address{{Iface: "enp7s0", Addr: "fe80::1", Scope: "link_local"}},
			GlobalIPs:            []string{},
			Listening:            []metrics.V6Listener{{Proto: "tcp", Bind: "[::]", Port: 22, Wildcard: true}},
			ListeningWildcardCnt: 1,
		},
		Devices:         []metrics.IPv6Device{{DeviceID: 1, Name: "pc", IP: "192.168.1.16", MAC: "aa:bb:cc:00:00:02", LinkLocal: []string{"fe80::2"}, Global: []string{}, ULA: []string{}}},
		NeighborsMiss:   []metrics.IPv6Neighbor{},
		Summary:         metrics.IPv6Summary{DevicesWithLinkLocal: 1, WildcardV6Listeners: 1, ExposedRisk: "none"},
		Notes:           []string{"internal only"},
		Recommendations: []string{"rec"},
	}
}

func seedDevice(t *testing.T, st *store.Store, d scanner.Device) scanner.Device {
	t.Helper()
	out, err := st.UpsertDevice(context.Background(), d)
	if err != nil {
		t.Fatalf("upsert device: %v", err)
	}
	return out
}

func TestMetricsEndpoints503WithoutService(t *testing.T) {
	srv, _ := newTestServer(t) // no Metrics option
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/metrics/health/targets", ""},
		{"PUT", "/api/metrics/health/targets", `{"device_ids":[]}`},
		{"POST", "/api/metrics/health/check", ""},
		{"GET", "/api/metrics/health/series?target_ip=192.168.1.1", ""},
		{"GET", "/api/metrics/health/summary", ""},
		{"POST", "/api/metrics/dns/test", ""},
		{"GET", "/api/metrics/dns", ""},
		{"POST", "/api/metrics/speed/test", ""},
		{"GET", "/api/metrics/speed", ""},
		{"GET", "/api/metrics/ipv6", ""},
		{"POST", "/api/metrics/ipv6/check", ""},
	} {
		rec := doJSON(t, srv.Handler(), tc.method, tc.path, tc.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Errorf("%s %s status = %d, want 503", tc.method, tc.path, rec.Code)
		}
	}
	// /api/services is derived from the store and works without Metrics.
	if rec := doJSON(t, srv.Handler(), "GET", "/api/services", ""); rec.Code != http.StatusOK {
		t.Errorf("services without metrics status = %d", rec.Code)
	}
}

func TestServicesEndpointDerivedFromDevices(t *testing.T) {
	srv, st := newTestServer(t)
	ctx := context.Background()
	gw, err := st.UpsertDevice(ctx, scanner.Device{MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", Hostname: "Huawei IGD",
		Type: scanner.TypeRouter, IsGateway: true, Online: true, OpenPorts: []int{80, 443}, Services: []string{"igd"}})
	if err != nil {
		t.Fatal(err)
	}
	desk, err := st.UpsertDevice(ctx, scanner.Device{MAC: "00:fa:00:00:00:03", IP: "192.168.1.18", Name: "Windows Desktop",
		Type: scanner.TypeComputer, Online: true, OpenPorts: []int{22, 80, 3389}, HTTPTitle: "401 Unauthorized", HTTPPort: 80})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:09", IP: "192.168.1.45", Type: scanner.TypeNAS,
		OpenPorts: []int{5000, 5001, 445}, Services: []string{"smb"}, Online: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{Network: scanner.NetworkTailnet, TailnetID: "n1", IP: "100.64.0.2", Hostname: "laptop", OS: "linux"}); err != nil {
		t.Fatal(err)
	}

	rec := doJSON(t, srv.Handler(), "GET", "/api/services", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("services status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Services       []metrics.ServiceItem `json:"services"`
		Count          int                   `json:"count"`
		ByKind         map[string]int        `json:"by_kind"`
		DevicesScanned int                   `json:"devices_scanned"`
		UpdatedAt      int64                 `json:"updated_at"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Count != len(resp.Services) || resp.Count == 0 || resp.DevicesScanned != 4 || resp.UpdatedAt == 0 {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.ByKind["web"] == 0 || resp.ByKind["ssh"] == 0 || resp.ByKind["rdp"] == 0 || resp.ByKind["router"] == 0 || resp.ByKind["nas"] == 0 {
		t.Errorf("by_kind = %v", resp.ByKind)
	}
	foundDeskWeb := false
	for _, it := range resp.Services {
		if it.DeviceID == desk.ID && it.Kind == "web" {
			foundDeskWeb = true
			if it.Label != "401 Unauthorized" || it.URL == nil || *it.URL != "http://192.168.1.18:80/" || it.Network != "lan" || it.DeviceName != "Windows Desktop" {
				t.Errorf("desktop web item = %+v", it)
			}
		}
		if it.DeviceID == gw.ID && it.Kind == "router" && (it.URL == nil || *it.URL != "http://192.168.1.1:80/") {
			t.Errorf("gateway router item = %+v", it)
		}
	}
	if !foundDeskWeb {
		t.Error("desktop web service missing")
	}
	// Filters.
	rec = doJSON(t, srv.Handler(), "GET", "/api/services?network=lan&kind=ssh", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("filtered status = %d", rec.Code)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.Count == 0 {
		t.Errorf("lan ssh filter empty")
	}
	for _, it := range resp.Services {
		if it.Network != "lan" || it.Kind != "ssh" {
			t.Errorf("filter leaked item: %+v", it)
		}
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/services?network=tailnet", "")
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	for _, it := range resp.Services {
		if it.Network != "tailnet" {
			t.Errorf("tailnet filter leaked item: %+v", it)
		}
	}
	// Invalid network filter -> 400.
	if rec := doJSON(t, srv.Handler(), "GET", "/api/services?network=bogus", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("bogus network status = %d", rec.Code)
	}
	// JSON shape: url key present (null when nil).
	raw := map[string]any{}
	_ = json.Unmarshal(doJSON(t, srv.Handler(), "GET", "/api/services", "").Body.Bytes(), &raw)
	for _, k := range []string{"services", "count", "by_kind", "devices_scanned", "updated_at"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("services JSON missing %q", k)
		}
	}
	first := raw["services"].([]any)[0].(map[string]any)
	for _, k := range []string{"id", "device_id", "device_name", "ip", "network", "kind", "label", "url", "ports", "protocol", "source", "confidence", "reason"} {
		if _, ok := first[k]; !ok {
			t.Errorf("service item JSON missing %q: %v", k, first)
		}
	}
}

func TestHealthTargetsAPIAndValidation(t *testing.T) {
	srv, st, _ := newMetricsTestServer(t, nil)
	ctx := context.Background()
	gw := seedDevice(t, st, scanner.Device{MAC: "00:e0:fc:00:00:01", IP: "192.168.1.1", IsGateway: true, Type: scanner.TypeRouter, Online: true})
	pc := seedDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.16", Type: scanner.TypeComputer, Online: true})
	tn, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{Network: scanner.NetworkTailnet, TailnetID: "n1", IP: "100.64.0.2", Hostname: "laptop"})
	if err != nil {
		t.Fatal(err)
	}

	rec := doJSON(t, srv.Handler(), "GET", "/api/metrics/health/targets", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET targets = %d", rec.Code)
	}
	var got metrics.HealthTargetsResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.MaxTargets != 8 || len(got.Targets) != 0 {
		t.Errorf("initial targets = %+v", got)
	}
	// PUT: gateway auto-included.
	rec = doJSON(t, srv.Handler(), "PUT", "/api/metrics/health/targets", `{"device_ids":[`+itoa(pc.ID)+`]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT targets = %d body=%s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if len(got.Targets) != 2 || got.Targets[0].DeviceID != gw.ID || !got.Targets[0].IsGateway || got.Targets[1].DeviceID != pc.ID {
		t.Errorf("targets after PUT = %+v", got.Targets)
	}
	// PUT tailnet -> 400.
	if rec := doJSON(t, srv.Handler(), "PUT", "/api/metrics/health/targets", `{"device_ids":[`+itoa(tn.ID)+`]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("tailnet PUT status = %d", rec.Code)
	}
	// PUT nonexistent -> 400.
	if rec := doJSON(t, srv.Handler(), "PUT", "/api/metrics/health/targets", `{"device_ids":[9999]}`); rec.Code != http.StatusBadRequest {
		t.Errorf("missing device PUT status = %d", rec.Code)
	}
	// Invalid JSON.
	if rec := doJSON(t, srv.Handler(), "PUT", "/api/metrics/health/targets", `{bad`); rec.Code != http.StatusBadRequest {
		t.Errorf("bad json status = %d", rec.Code)
	}
	// Over the limit -> 400 + max_targets.
	smallSrv, smallSt, _ := newMetricsTestServer(t, func(o *metrics.Options) { o.HealthMaxTargets = 1 })
	_ = smallSt
	sd := seedDevice(t, smallSt, scanner.Device{MAC: "aa:bb:cc:00:00:03", IP: "192.168.1.17", Online: true})
	sg := seedDevice(t, smallSt, scanner.Device{MAC: "aa:bb:cc:00:00:04", IP: "192.168.1.1", IsGateway: true, Online: true})
	_ = sg
	rec = doJSON(t, smallSrv.Handler(), "PUT", "/api/metrics/health/targets", `{"device_ids":[`+itoa(sd.ID)+`]}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("over-limit status = %d body=%s", rec.Code, rec.Body.String())
	}
	var errResp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &errResp)
	if errResp["max_targets"].(float64) != 1 || errResp["error"] == nil {
		t.Errorf("over-limit body = %v", errResp)
	}

	// POST /check -> 202, then series & summary have data.
	rec = doJSON(t, srv.Handler(), "POST", "/api/metrics/health/check", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("check status = %d", rec.Code)
	}
	var acc map[string]bool
	_ = json.Unmarshal(rec.Body.Bytes(), &acc)
	if !acc["accepted"] {
		t.Errorf("check body = %v", acc)
	}
	// Wait for the async round.
	deadline := time.Now().Add(3 * time.Second)
	for {
		s, _ := srv.metrics.Health().Summary(ctx, "1h")
		if len(s.Targets) > 0 && s.Targets[0].Status != "unknown" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("health check round did not complete")
		}
		time.Sleep(20 * time.Millisecond)
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/health/series?target_ip=192.168.1.1&range=6h", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("series status = %d body=%s", rec.Code, rec.Body.String())
	}
	var series metrics.HealthSeriesResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &series)
	if len(series.Points) != 1 || series.DeviceID == nil || *series.DeviceID != gw.ID || series.Range != "6h" || series.IntervalSec != 0 {
		t.Errorf("series = %+v", series)
	}
	// By device_id.
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/health/series?device_id="+itoa(gw.ID)+"&range=1h", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("series by device status = %d", rec.Code)
	}
	// Validation errors.
	for _, q := range []string{
		"/api/metrics/health/series?range=6h", // no target
		"/api/metrics/health/series?target_ip=1.2.3.4&range=2h",
		"/api/metrics/health/series?device_id=abc",
		"/api/metrics/health/series?device_id=9999",
		"/api/metrics/health/summary?range=bogus",
	} {
		rec := doJSON(t, srv.Handler(), "GET", q, "")
		want := http.StatusBadRequest
		if strings.Contains(q, "9999") {
			want = http.StatusNotFound
		}
		if rec.Code != want {
			t.Errorf("%s status = %d, want %d", q, rec.Code, want)
		}
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/health/summary?range=1h", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("summary status = %d", rec.Code)
	}
	var summary metrics.HealthSummaryResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &summary)
	if summary.Range != "1h" || len(summary.Targets) != 2 || summary.Targets[0].Status != "ok" || summary.Targets[0].LastRTTMS == nil || *summary.Targets[0].LastRTTMS != 1.25 {
		t.Errorf("summary = %+v", summary)
	}
}

func TestDNSSpeedIPv6API(t *testing.T) {
	srv, st, _ := newMetricsTestServer(t, nil)
	ctx := context.Background()
	seedDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.16", Online: true})

	// DNS test -> 200 with results; then GET series.
	rec := doJSON(t, srv.Handler(), "POST", "/api/metrics/dns/test", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("dns test status = %d body=%s", rec.Code, rec.Body.String())
	}
	var dnsResp metrics.DNSTestResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &dnsResp)
	if dnsResp.Resolver != "system" || dnsResp.RanAt == 0 || len(dnsResp.Results) != 4 {
		t.Errorf("dns test = %+v", dnsResp)
	}
	for _, r := range dnsResp.Results {
		if !r.OK || len(r.IPs) != 2 || r.Domain == "" {
			t.Errorf("dns result = %+v", r)
		}
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/dns?range=24h", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("dns GET status = %d", rec.Code)
	}
	var dnsSeries metrics.DNSSeriesResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &dnsSeries)
	if dnsSeries.Range != "24h" || dnsSeries.Resolver != "system" {
		t.Errorf("dns series header = range %q resolver %q", dnsSeries.Range, dnsSeries.Resolver)
	}
	if len(dnsSeries.Series) != 4 || dnsSeries.LastRunAt == 0 || dnsSeries.IntervalSec != 0 {
		t.Errorf("dns series = %+v", dnsSeries)
	}
	if rec := doJSON(t, srv.Handler(), "GET", "/api/metrics/dns?range=2h", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("dns bad range status = %d", rec.Code)
	}

	// Speed test -> 202; second during flight -> 409 busy; wait, GET.
	rec = doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("speed test status = %d", rec.Code)
	}
	var acc map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &acc)
	if acc["accepted"] != true || acc["running"] != true {
		t.Errorf("speed test body = %v", acc)
	}
	// The fake runner finishes almost instantly; poll for completion.
	deadline := time.Now().Add(2 * time.Second)
	for srv.metrics.Speed().Running() {
		if time.Now().After(deadline) {
			t.Fatal("speed test did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/speed?range=7d", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("speed GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	var sp metrics.SpeedResponse
	_ = json.Unmarshal(rec.Body.Bytes(), &sp)
	if sp.Range != "7d" || sp.Latest == nil || sp.Latest.Mbps != 77.7 || sp.Summary.Samples != 1 || sp.Running {
		t.Errorf("speed resp = %+v", sp)
	}
	if rec := doJSON(t, srv.Handler(), "GET", "/api/metrics/speed?range=6h", ""); rec.Code != http.StatusBadRequest {
		t.Errorf("speed bad range status = %d", rec.Code)
	}

	// IPv6: GET auto-generates the first snapshot; POST check returns a fresh one.
	rec = doJSON(t, srv.Handler(), "GET", "/api/metrics/ipv6", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("ipv6 GET status = %d body=%s", rec.Code, rec.Body.String())
	}
	var snap metrics.IPv6Snapshot
	_ = json.Unmarshal(rec.Body.Bytes(), &snap)
	if !snap.Available || snap.Summary.WildcardV6Listeners != 1 || len(snap.Host.Listening) != 1 {
		t.Errorf("ipv6 snapshot = %+v", snap)
	}
	rec = doJSON(t, srv.Handler(), "POST", "/api/metrics/ipv6/check", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("ipv6 check status = %d", rec.Code)
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &snap)
	if !snap.Available || snap.IntervalSec != 0 {
		t.Errorf("ipv6 check snapshot = %+v", snap)
	}
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM ipv6_snapshots`).Scan(&n)
	if n != 2 {
		t.Errorf("ipv6 snapshots = %d, want 2", n)
	}
	_ = ctx
}

func TestSpeedBusyConflictAPI(t *testing.T) {
	block := make(chan struct{})
	started := make(chan struct{}, 1)
	srv, _, _ := newMetricsTestServer(t, func(o *metrics.Options) {
		o.SpeedRunner = speedRunnerFunc(func(ctx context.Context, url string, maxBytes int64, timeout time.Duration) metrics.SpeedResult {
			select {
			case started <- struct{}{}:
			default:
			}
			<-block
			return metrics.SpeedResult{TS: time.Now().Unix(), Bytes: 10, OK: true, Mbps: 1}
		})
	})
	rec := doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", "")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("first status = %d", rec.Code)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("runner did not start")
	}
	rec = doJSON(t, srv.Handler(), "POST", "/api/metrics/speed/test", "")
	if rec.Code != http.StatusConflict {
		t.Fatalf("busy status = %d body=%s", rec.Code, rec.Body.String())
	}
	var body map[string]string
	_ = json.Unmarshal(rec.Body.Bytes(), &body)
	if body["code"] != "busy" || body["error"] != "测速进行中" {
		t.Errorf("busy body = %v", body)
	}
	close(block)
	deadline := time.Now().Add(2 * time.Second)
	for srv.metrics.Speed().Running() {
		if time.Now().After(deadline) {
			t.Fatal("speed test did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// syncRecorder is a goroutine-safe ResponseRecorder for SSE tests (handler
// writes from its own goroutine while the test polls the body).
type syncRecorder struct {
	mu  sync.Mutex
	buf strings.Builder
	hdr http.Header
}

func newSyncRecorder() *syncRecorder { return &syncRecorder{hdr: http.Header{}} }

func (r *syncRecorder) Header() http.Header { return r.hdr }
func (r *syncRecorder) WriteHeader(int)     {}
func (r *syncRecorder) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.Write(p)
}
func (r *syncRecorder) Flush() {}
func (r *syncRecorder) String() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.buf.String()
}

func TestMetricsSSEEvent(t *testing.T) {
	srv, st, _ := newMetricsTestServer(t, nil)
	center := notify.NewCenter(st)
	srv.center = center
	seedDevice(t, st, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.16", Online: true})
	events, cancel := center.Subscribe()
	defer cancel()

	rec := newSyncRecorder()
	req := httptest.NewRequest("GET", "/api/events", nil)
	ctx, cancelReq := context.WithCancel(req.Context())
	defer cancelReq()
	req = req.WithContext(ctx)
	done := make(chan struct{})
	go func() {
		srv.Handler().ServeHTTP(rec, req)
		close(done)
	}()
	// Wait for the hello frame, then trigger a metrics event.
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(rec.String(), "event: hello") {
		if time.Now().After(deadline) {
			t.Fatal("SSE hello not received")
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Direct broadcast is what every metrics sub-service emits; verify the
	// SSE handler forwards EventMetrics as `event: metrics`.
	center.Broadcast(notify.Event{Type: notify.EventMetrics, Payload: map[string]any{"kind": "health", "at": 123}, At: 123})
	deadline = time.Now().Add(2 * time.Second)
	for !strings.Contains(rec.String(), "event: metrics") {
		if time.Now().After(deadline) {
			t.Fatalf("SSE metrics frame missing: %q", rec.String())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(rec.String(), `"kind":"health"`) {
		t.Errorf("SSE payload missing kind: %q", rec.String())
	}
	cancelReq()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
	}
	// Also exercise a real sub-service event (IPv6 snapshot via POST check).
	rec2 := doJSON(t, srv.Handler(), "POST", "/api/metrics/ipv6/check", "")
	if rec2.Code != http.StatusOK {
		t.Fatalf("ipv6 check status = %d", rec2.Code)
	}
	select {
	case ev := <-events:
		if ev.Type != notify.EventMetrics {
			t.Errorf("event type = %q", ev.Type)
		}
	default:
		t.Errorf("expected a metrics event from ipv6 check")
	}
}
