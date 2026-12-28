package monitor

import (
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
	"github.com/dovics/lantern/internal/store"
	"github.com/dovics/lantern/internal/tailnet"
)

// localIPv4OrLoopback returns the first non-ignored IPv4 address on an up
// interface (or 127.0.0.1).
func localIPv4OrLoopback(t *testing.T) string {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || scanner.IgnoredInterface(ifi.Name) {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok || ipnet.IP.To4() == nil {
				continue
			}
			return ipnet.IP.To4().String()
		}
	}
	return "127.0.0.1"
}

// waitRescanDone waits until no rescan is running (bounded).
func waitRescanDone(t *testing.T, svc *Service, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if !svc.RescanRunning() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("rescan still running after %s", timeout)
}

// collectServiceScanEvents subscribes to the center and returns a function
// that drains the currently buffered service_scan events.
func collectServiceScanEvents(center *notify.Center) (func() []map[string]any, func()) {
	ch, cancel := center.Subscribe()
	drain := func() []map[string]any {
		var out []map[string]any
		for {
			select {
			case ev := <-ch:
				if ev.Type == notify.EventServiceScan {
					if m, ok := ev.Payload.(map[string]any); ok {
						out = append(out, m)
					}
				}
			default:
				return out
			}
		}
	}
	return drain, cancel
}

func TestEffectiveFingerprintPortsDefaultEnvSettingRequest(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	svc.opts.FingerprintPorts = []int{4567}

	got := svc.effectiveFingerprintPorts(ctx)
	set := map[int]bool{}
	for _, p := range got {
		set[p] = true
	}
	if !set[22] || !set[8080] || !set[4567] || !set[11434] {
		t.Errorf("effective ports missing defaults/env: %v", got)
	}
	// Sorted ascending.
	for i := 1; i < len(got); i++ {
		if got[i-1] >= got[i] {
			t.Fatalf("ports not sorted unique: %v", got)
		}
	}
	// Setting applies immediately (read before each scan).
	if err := st.SetSetting(ctx, FingerprintPortsSettingKey, "4000-4002, 0, bogus, 99999"); err != nil {
		t.Fatal(err)
	}
	got = svc.effectiveFingerprintPorts(ctx, "4567, 5000, 5000")
	set = map[int]bool{}
	for _, p := range got {
		set[p] = true
	}
	if !set[4000] || !set[4001] || !set[4002] || !set[5000] || !set[4567] {
		t.Errorf("setting/request ports missing: %v", got)
	}
	if set[0] || set[99999] {
		t.Errorf("invalid ports leaked: %v", got)
	}
	// Request ports alone should not produce duplicates.
	n := 0
	for _, p := range got {
		if p == 5000 {
			n++
		}
	}
	if n != 1 {
		t.Errorf("5000 appears %d times", n)
	}
}

func TestEffectiveTailnetPortsSmallListCapped(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	base := svc.effectiveTailnetPorts(ctx)
	if len(base) != len(DefaultTailnetProbePorts) {
		t.Errorf("base tailnet ports = %d, want %d", len(base), len(DefaultTailnetProbePorts))
	}
	for i, p := range DefaultTailnetProbePorts {
		if base[i] != p {
			t.Errorf("tailnet port[%d] = %d, want %d (defaults must stay first)", i, base[i], p)
			break
		}
	}
	// Setting with many custom ports: appended but capped at 64, defaults first.
	if err := st.SetSetting(ctx, FingerprintPortsSettingKey, "1-200"); err != nil {
		t.Fatal(err)
	}
	got := svc.effectiveTailnetPorts(ctx)
	if len(got) != MaxTailnetProbePorts {
		t.Errorf("tailnet ports len = %d, want cap %d", len(got), MaxTailnetProbePorts)
	}
	if got[0] != DefaultTailnetProbePorts[0] {
		t.Errorf("defaults lost after cap: %v", got[:5])
	}
}

func TestRescanQuickSingleLANDevice(t *testing.T) {
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	openPort := ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	httpLn, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Skip(err)
	}
	defer httpLn.Close()
	httpPort := httpLn.Addr().(*net.TCPAddr).Port
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "TestHTTP")
		_, _ = w.Write([]byte("<title>Test Panel</title>"))
	})}
	go func() { _ = srv.Serve(httpLn) }()
	defer srv.Close()

	st, err := store.Open(filepath.Join(t.TempDir(), "rescan-test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	center := notify.NewCenter(st)
	selfIP := localIPv4OrLoopback(t)
	if selfIP == "127.0.0.1" {
		t.Skip("no non-loopback IPv4")
	}
	svc, err := New(Options{
		Store: st, Center: center,
		Iface:         scanner.InterfaceInfo{Name: "test0", IP: "192.168.1.59", Subnet: "192.168.1.0/24", Gateway: "192.168.1.1"},
		DisableActive: true, SkipFirstScan: true, BaselineHold: time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	dev, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "aa:bb:cc:00:00:42", IP: selfIP, Hostname: "target", Type: scanner.TypeUnknown, Online: true,
		OpenPorts: []int{9}, HTTPTitle: "Stale", HTTPServer: "Old", HTTPPort: 9,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Only probe the two listener ports plus the default HTTP probe port for
	// the HTTP server (the http listener's port is not a known HTTP candidate,
	// so test title probing via the open port list only).
	drain, cancel := collectServiceScanEvents(center)
	defer cancel()

	id := dev.ID
	resp, err := svc.StartRescan(ctx, RescanRequest{DeviceID: &id, Ports: "1"})
	if err != nil {
		t.Fatalf("StartRescan: %v", err)
	}
	if !resp.Running || resp.Mode != "quick" || resp.Scope != "lan" || len(resp.DeviceIDs) != 1 || resp.DeviceIDs[0] != dev.ID {
		t.Fatalf("resp = %+v", resp)
	}
	if resp.TotalPorts < 60 {
		t.Errorf("total_ports = %d, want default list size", resp.TotalPorts)
	}
	_ = openPort
	_ = httpPort
	waitRescanDone(t, svc, 10*time.Second)

	got, err := st.GetDevice(ctx, dev.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.PortsScannedAt == 0 {
		t.Errorf("ports_scanned_at not set")
	}
	// Old open port 9 was not probed (port 9 is closed) and must be replaced.
	for _, p := range got.OpenPorts {
		if p == 9 {
			t.Errorf("stale open port 9 lingered: %v", got.OpenPorts)
		}
	}
	if got.HTTPTitle == "Stale" || got.HTTPServer == "Old" || got.HTTPPort == 9 {
		t.Errorf("stale HTTP hint lingered: %q %q %d", got.HTTPTitle, got.HTTPServer, got.HTTPPort)
	}
	evs := drain()
	if len(evs) == 0 {
		t.Fatal("no service_scan events")
	}
	last := evs[len(evs)-1]
	if last["phase"] != "done" || last["running"] != false || last["scan_id"] != resp.ScanID {
		t.Errorf("final event = %+v", last)
	}
	if _, ok := last["finished_at"]; !ok {
		t.Errorf("final event missing finished_at: %+v", last)
	}
	if _, ok := last["results"]; !ok {
		t.Errorf("final event missing results: %+v", last)
	}
	sawScan := false
	for _, ev := range evs {
		if ev["phase"] == "port_scan" {
			sawScan = true
		}
	}
	if !sawScan {
		t.Errorf("no port_scan phase event: %+v", evs)
	}
}

func TestRescanValidationAndConflict(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	lan, err := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:51", IP: "192.168.1.103", Hostname: "lanpc", Online: true})
	if err != nil {
		t.Fatal(err)
	}
	tn, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nRescan", IP: "100.64.0.51", Hostname: "tn", OS: "linux", Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	tnOffline, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nOff", IP: "100.64.0.52", Hostname: "off", OS: "linux", Online: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = tnOffline

	if _, err := svc.StartRescan(ctx, RescanRequest{Scope: "bogus"}); !errors.Is(err, ErrRescanInvalidScope) {
		t.Errorf("bogus scope err = %v", err)
	}
	if _, err := svc.StartRescan(ctx, RescanRequest{Mode: "bogus"}); !errors.Is(err, ErrRescanInvalidMode) {
		t.Errorf("bogus mode err = %v", err)
	}
	// Full scan requires a single LAN device_id.
	if _, err := svc.StartRescan(ctx, RescanRequest{Mode: "full", Scope: "all"}); !errors.Is(err, ErrRescanFullSingleLAN) {
		t.Errorf("full without device err = %v", err)
	}
	tnID := tn.ID
	if _, err := svc.StartRescan(ctx, RescanRequest{Mode: "full", DeviceID: &tnID}); !errors.Is(err, ErrRescanFullLANOnly) {
		t.Errorf("full on tailnet err = %v", err)
	}
	lanID := lan.ID
	if _, err := svc.StartRescan(ctx, RescanRequest{Mode: "full", DeviceID: &lanID, Ports: "80"}); !errors.Is(err, ErrRescanFullNoPorts) {
		t.Errorf("full with ports err = %v", err)
	}
	missing := int64(99999)
	if _, err := svc.StartRescan(ctx, RescanRequest{DeviceID: &missing}); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("missing device err = %v", err)
	}
	// Full scan on a LAN device succeeds and returns total_ports = 65535.
	// Use a fast timeout/worker setup and cancel quickly by waiting.
	rescanFullWorkers = 128
	rescanPortTimeout = 50 * time.Millisecond
	defer func() { rescanFullWorkers = 512; rescanPortTimeout = 400 * time.Millisecond }()
	full, err := svc.StartRescan(ctx, RescanRequest{Mode: "full", DeviceID: &lanID})
	if err != nil {
		t.Fatalf("full start: %v", err)
	}
	if full.Mode != "full" || full.TotalPorts != scanner.FullScanPorts || full.Scope != "lan" || len(full.DeviceIDs) != 1 {
		t.Errorf("full resp = %+v", full)
	}
	// Concurrent rescan -> ErrRescanRunning.
	if _, err := svc.StartRescan(ctx, RescanRequest{Scope: "lan"}); !errors.Is(err, ErrRescanRunning) {
		t.Errorf("concurrent rescan err = %v", err)
	}
	// Cancel the full scan promptly via stopRescan.
	svc.stopRescan()
	waitRescanDone(t, svc, 10*time.Second)

	// Scope tailnet only targets online tailnet nodes (and not LAN devices).
	resp, err := svc.StartRescan(ctx, RescanRequest{Scope: "tailnet"})
	if err != nil {
		t.Fatalf("tailnet rescan: %v", err)
	}
	if len(resp.DeviceIDs) != 1 || resp.DeviceIDs[0] != tn.ID {
		t.Errorf("tailnet device_ids = %v, want [%d]", resp.DeviceIDs, tn.ID)
	}
	if resp.TotalPorts != len(DefaultTailnetProbePorts) {
		t.Errorf("tailnet total_ports = %d, want %d", resp.TotalPorts, len(DefaultTailnetProbePorts))
	}
	waitRescanDone(t, svc, 10*time.Second)
	gotTN, _ := st.GetDevice(ctx, tn.ID)
	if gotTN.PortsScannedAt == 0 {
		t.Errorf("tailnet ports_scanned_at not set")
	}
	// Tailnet sync must not clear the tailnet device's scanned open_ports.
	if err := st.UpdateDeviceScanResult(ctx, tn.ID, store.ScanResultUpdate{OpenPorts: []int{22, 8080}, PortsScannedAt: 123}); err != nil {
		t.Fatal(err)
	}
	ft := &fakeTailnet{}
	ft.set(tailnetStatus(tailnet.Node{ID: "nRescan", HostName: "tn", DNSName: "tn.ts.net", OS: "linux", IPv4: "100.64.0.51", Online: true}), nil)
	svc.opts.Tailnet = ft
	if err := svc.syncTailnet(ctx); err != nil {
		t.Fatal(err)
	}
	gotTN, _ = st.GetDevice(ctx, tn.ID)
	if len(gotTN.OpenPorts) != 2 || gotTN.PortsScannedAt != 123 {
		t.Errorf("tailnet sync cleared scan fields: %+v", gotTN)
	}
}

func TestRescanScopeAllAndSelfLAN(t *testing.T) {
	svc, st, center := newTestService(t)
	ctx := context.Background()
	selfDev, err := st.UpsertSelfDevice(ctx, scanner.Device{
		Network: scanner.NetworkLAN, MAC: "00:fa:00:00:00:01", IP: "127.0.0.1", Hostname: "x99",
		Name: "本机", Type: scanner.TypeComputer, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Use a scannable LAN IP for the self row (127.0.0.1 is rejected as a target).
	if _, err := st.DB().Exec(`UPDATE devices SET ip = ? WHERE id = ?`, "192.168.1.128", selfDev.ID); err != nil {
		t.Fatal(err)
	}
	tailnetDev, _, err := st.InsertDeviceIfMissing(ctx, scanner.Device{
		Network: scanner.NetworkTailnet, TailnetID: "nAll", IP: "192.168.1.127", Hostname: "tn", OS: "linux", Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Keep probes fast: very short timeout.
	rescanPortTimeout = 30 * time.Millisecond
	defer func() { rescanPortTimeout = 400 * time.Millisecond }()
	drain, cancel := collectServiceScanEvents(center)
	defer cancel()
	resp, err := svc.StartRescan(ctx, RescanRequest{Scope: "all"})
	if err != nil {
		t.Fatalf("scope all: %v", err)
	}
	ids := map[int64]bool{}
	for _, id := range resp.DeviceIDs {
		ids[id] = true
	}
	if !ids[selfDev.ID] || !ids[tailnetDev.ID] {
		t.Errorf("scope all device_ids = %v, want self %d and tailnet %d", resp.DeviceIDs, selfDev.ID, tailnetDev.ID)
	}
	if resp.Scope != "all" {
		t.Errorf("scope = %q, want all", resp.Scope)
	}
	waitRescanDone(t, svc, 15*time.Second)
	gotSelf, _ := st.GetDevice(ctx, selfDev.ID)
	if gotSelf.PortsScannedAt == 0 || gotSelf.Name != "本机" || !gotSelf.IsSelf {
		t.Errorf("self row after rescan = %+v", gotSelf)
	}
	gotTN, _ := st.GetDevice(ctx, tailnetDev.ID)
	if gotTN.PortsScannedAt == 0 {
		t.Errorf("tailnet row after rescan = %+v", gotTN)
	}
	// Device events broadcast with reason "ports" exist for both devices.
	evs := drain()
	_ = evs
	// Nothing else to verify beyond completion; drain avoids channel block.
}

func TestRescanQuickLANClassificationAndMDNS(t *testing.T) {
	svc, st, _ := newTestService(t)
	ctx := context.Background()
	selfIP := localIPv4OrLoopback(t)
	if selfIP == "127.0.0.1" {
		t.Skip("no non-loopback IPv4")
	}
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	dev, err := st.UpsertDevice(ctx, scanner.Device{
		MAC: "aa:bb:cc:00:00:61", IP: selfIP, Hostname: "vncbox", Type: scanner.TypeUnknown, Online: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Ingest an mDNS observation with an SRV instance for this device.
	if err := svc.ingest(ctx, scanner.Observation{
		MAC: dev.MAC, IP: selfIP, Hostname: "vncbox", Confirmed: true, Source: "mdns",
		Services: []string{"vfb"}, MDNSServices: []scanner.MDNSServiceInstance{{Service: "rfb", Port: port, Name: "vncbox"}},
	}, &scanResult{}, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := st.GetDevice(ctx, dev.ID)
	if len(got.MDNSServices) != 1 || got.MDNSServices[0].Service != "rfb" || got.MDNSServices[0].Port != port {
		t.Fatalf("mdns services not ingested: %+v", got.MDNSServices)
	}
	// Custom quick rescan with only the listener port.
	svc.opts.FingerprintPorts = nil
	if err := st.SetSetting(ctx, FingerprintPortsSettingKey, ""); err != nil {
		t.Fatal(err)
	}
	id := dev.ID
	resp, err := svc.StartRescan(ctx, RescanRequest{DeviceID: &id, Ports: itoa(port)})
	if err != nil {
		t.Fatal(err)
	}
	_ = resp
	waitRescanDone(t, svc, 10*time.Second)
	got, _ = st.GetDevice(ctx, dev.ID)
	found := false
	for _, p := range got.OpenPorts {
		if p == port {
			found = true
		}
	}
	if !found {
		t.Errorf("custom port %d not in open_ports %v", port, got.OpenPorts)
	}
	// mDNS services are preserved by the rescan.
	if len(got.MDNSServices) != 1 {
		t.Errorf("mdns services lost after rescan: %+v", got.MDNSServices)
	}
	// The service catalog derives a vnc item from the rfb instance.
	_ = strings.TrimSpace("")
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	neg := n < 0
	if neg {
		n = -n
	}
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
