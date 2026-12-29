package scanner

import (
	"context"
	"net"
	"reflect"
	"testing"
	"time"
)

func TestParsePortSpec(t *testing.T) {
	ports, warns := ParsePortSpec("3000, 8080,9000-9010,3000, 0, 70000, abc, 50-10, 80-80", 0)
	if len(warns) != 4 {
		t.Errorf("warnings = %d (%v), want 4 (0, 70000, abc, 50-10)", len(warns), warns)
	}
	want := []int{80, 3000, 8080}
	for p := 9000; p <= 9010; p++ {
		want = append(want, p)
	}
	// sorted
	if len(want) > 1 && want[len(want)-1] < 3000 {
		t.Fatal("test setup bug")
	}
	gotSet := map[int]bool{}
	for _, p := range ports {
		gotSet[p] = true
	}
	for _, w := range want {
		if !gotSet[w] {
			t.Errorf("missing port %d in %v", w, ports)
		}
	}
	if len(ports) != len(want) {
		t.Errorf("ports len = %d, want %d (%v)", len(ports), len(want), ports)
	}
	for i := 1; i < len(ports); i++ {
		if ports[i-1] >= ports[i] {
			t.Errorf("not sorted unique: %v", ports)
			break
		}
	}
	// Cap: range bigger than max keeps the lowest max ports.
	ports, warns = ParsePortSpec("1-100", 10)
	if len(ports) != 10 || ports[0] != 1 || ports[9] != 10 {
		t.Errorf("capped = %v", ports)
	}
	if len(warns) != 1 {
		t.Errorf("cap warning missing: %v", warns)
	}
	// Empty / whitespace yields no ports and no warnings.
	if ports, warns := ParsePortSpec("  , ", 0); len(ports) != 0 || len(warns) != 0 {
		t.Errorf("empty parse = %v %v", ports, warns)
	}
}

func TestMergePortLists(t *testing.T) {
	got := MergePortLists([]int{22, 80}, []int{80, 443, 0, 70000})
	if !reflect.DeepEqual(got, []int{22, 80, 443}) {
		t.Errorf("MergePortLists = %v", got)
	}
	ordered := MergePortListsOrdered([]int{22, 80}, []int{443, 80, 3000})
	if !reflect.DeepEqual(ordered, []int{22, 80, 443, 3000}) {
		t.Errorf("MergePortListsOrdered = %v", ordered)
	}
}

func TestDefaultFingerprintPortsCoverage(t *testing.T) {
	if len(DefaultFingerprintPorts) > 70 {
		t.Errorf("DefaultFingerprintPorts has %d entries; keep <= 70 so startup scans stay fast", len(DefaultFingerprintPorts))
	}
	seen := map[int]bool{}
	for _, p := range DefaultFingerprintPorts {
		if p < 1 || p > 65535 {
			t.Errorf("invalid default port %d", p)
		}
		if seen[p] {
			t.Errorf("duplicate default port %d", p)
		}
		seen[p] = true
	}
	// Original 33 ports stay covered.
	for _, p := range []int{22, 80, 88, 139, 443, 445, 515, 548, 631, 1883, 2869, 3389, 3689, 4533, 5000, 5001, 5353, 5900, 5985, 62078, 7000, 7001, 8008, 8009, 8080, 8096, 8883, 9100, 32400, 49152, 49153, 49154} {
		if !seen[p] {
			t.Errorf("original default port %d missing", p)
		}
	}
	// New kinds' ports are covered.
	for _, p := range []int{554, 5901, 8554, 11434, 8081, 8088, 8090, 8123, 9000, 9090, 9091, 9222, 10000, 18080, 27017, 30000} {
		if !seen[p] {
			t.Errorf("extended default port %d missing", p)
		}
	}
	// HTTP probe candidates only contain plain-HTTP ports (no TLS-only ones).
	httpSet := map[int]bool{}
	for _, p := range defaultHTTPProbePorts {
		httpSet[p] = true
		if p == 443 || p == 5001 || p == 8443 || p == 9443 {
			t.Errorf("TLS-only port %d must not be in defaultHTTPProbePorts", p)
		}
	}
	for _, p := range []int{80, 631, 5000, 8008, 8080, 2869, 3000, 8081, 9000, 9090, 11434} {
		if !httpSet[p] {
			t.Errorf("HTTP probe candidate port %d missing", p)
		}
	}
}

func TestFullPortScanLoopback(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skipf("cannot bind loopback: %v", err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	ln2, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln2.Close()
	port2 := ln2.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	go func() {
		for {
			c, err := ln2.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()

	// scanPortRange over the range containing the listeners (ranges include
	// 127.0.0.1 which ParseIdentityIP rejects; loopback is a valid probe IP
	// for a full scan, so use FullPortScan-style identity check via a helper
	// that bypasses IsIgnoredIPv4? scanPortRange shares ParseIdentityIP, and
	// 127.0.0.1 is ignored, so test the range scanner through a non-ignored
	// local IP when available.
	selfIP := localIPv4OrLoopback(t)
	if selfIP == "127.0.0.1" {
		t.Skip("no non-loopback IPv4 available for full port scan test")
	}
	ln3, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln3.Close()
	p3 := ln3.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := ln3.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	_ = port
	_ = port2

	lo, hi := 1, 65535
	// Restrict to a small range around p3 to keep the test fast.
	lo, hi = p3-50, p3+50
	if lo < 1 {
		lo = 1
	}
	if hi > 65535 {
		hi = 65535
	}
	var lastDone, lastTotal int
	open := scanPortRange(context.Background(), selfIP, lo, hi, 200*time.Millisecond, 64, func(done, total int, snap []int) {
		lastDone, lastTotal = done, total
	})
	if lastTotal != hi-lo+1 || lastDone != hi-lo+1 {
		t.Errorf("progress = %d/%d, want %d", lastDone, lastTotal, hi-lo+1)
	}
	found := false
	for _, p := range open {
		if p == p3 {
			found = true
		}
	}
	if !found {
		t.Errorf("listener port %d not found in %v", p3, open)
	}

	// FullPortScan rejects invalid IPs and returns empty.
	if bad := FullPortScan(context.Background(), "not-an-ip", 50*time.Millisecond, 8, nil); len(bad) != 0 {
		t.Errorf("bad IP full scan = %v", bad)
	}
	// Cancellation stops the scan promptly.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	_ = FullPortScan(ctx, selfIP, 100*time.Millisecond, 32, nil)
	if time.Since(start) > 2*time.Second {
		t.Errorf("canceled full scan took %s", time.Since(start))
	}
}

func TestProbeTCPPorts(t *testing.T) {
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Skip(err)
	}
	defer ln.Close()
	p := ln.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	selfIP := localIPv4OrLoopback(t)
	if selfIP == "127.0.0.1" {
		t.Skip("no non-loopback IPv4")
	}
	open := ProbeTCPPorts(context.Background(), selfIP, []int{p, 1}, 150*time.Millisecond, 8)
	if len(open) != 1 || open[0] != p {
		t.Errorf("ProbeTCPPorts = %v, want [%d]", open, p)
	}
	if bad := ProbeTCPPorts(context.Background(), "bad", []int{80}, 50*time.Millisecond, 4); len(bad) != 0 {
		t.Errorf("bad ip = %v", bad)
	}
}
