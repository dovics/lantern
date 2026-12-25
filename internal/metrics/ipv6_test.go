package metrics

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/dovics/lantern/internal/notify"
	"github.com/dovics/lantern/internal/scanner"
)

func TestParseProcIPv6Hex(t *testing.T) {
	cases := []struct {
		hex  string
		want string
	}{
		{"00000000000000000000000000000000", "::"},
		{"00000000000000000000000001000000", "::1"},
		{"5C117AFD0000E0A10000000002000000", "fd7a:115c:a1e0::2"},
	}
	for _, c := range cases {
		got, ok := parseProcIPv6Hex(c.hex)
		if !ok || got != c.want {
			t.Errorf("parseProcIPv6Hex(%s) = %q ok=%v, want %q", c.hex, got, ok, c.want)
		}
	}
	if _, ok := parseProcIPv6Hex("short"); ok {
		t.Error("short hex should fail")
	}
}

const procTCP6Fixture = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 00000000000000000000000000000000:0016 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 100 1 0000000000000000 100 0 0 10 0
   1: 00000000000000000000000000000000:0050 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 101 1 0000000000000000 100 0 0 10 0
   2: 00000000000000000000000001000000:1F90 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 102 1 0000000000000000 100 0 0 10 0
   3: 5C117AFD0000E0A10000000002000000:1F91 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 103 1 0000000000000000 100 0 0 10 0
   4: 00000000000000000000000000000000:01BB 00000000000000000000000000000000:0000 0A
   5: 00000000000000000000000000000000:0051 010000007F0000000000000000000000:0000 01 00000000:00000000 00:00000000 00000000     0        0 104 1 0000000000000000 100 0 0 10 0
   6: B80D0120000000000000000000000000:1538 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 105 1
`
const procUDP6Fixture = `  sl  local_address                         remote_address                        st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode ref pointer drops
 2160: 00000000000000000000000000000000:0222 00000000000000000000000000000000:0000 07 00000000:00000000 00:00000000 00000000     0        0 201 2 0
  100: 00000000000000000000000000000000:14E9 00000000000000000000000000000000:0000 01 00000000:00000000 00:00000000 00000000     0        0 202 2 0
`

func TestParseProcNet6(t *testing.T) {
	tcp := ParseProcNet6(procTCP6Fixture, "tcp", "0A")
	// All-zero :: listeners: 22, 80, 443 (plus ::1 and the specific global
	// ::ffff? no: ::1 is filtered, the global fd7a is kept, the 2001:db8::/32
	// link-like global? Wait: B80D0120 = 20:01:0d:b8 -> 2001:db8:: which is
	// documentation space inside 2000::/3, kept).
	// Row 3 is a specific global address bind, row 6 is 2001:db8::.
	want := map[string]V6Listener{}
	for _, l := range tcp {
		want[l.Bind+":"+itoa(l.Port)] = l
	}
	if len(tcp) != 5 {
		t.Fatalf("tcp listeners = %+v, want 5 (22,80,443 wildcard + specific fd7a:8081 and 2001:db8::5432)", tcp)
	}
	if l, ok := want["[::]:22"]; !ok || !l.Wildcard || l.Proto != "tcp" {
		t.Errorf("port 22 listener = %+v", l)
	}
	if l, ok := want["[::]:80"]; !ok || !l.Wildcard {
		t.Errorf("port 80 listener = %+v", l)
	}
	if l, ok := want["[::]:443"]; !ok || !l.Wildcard {
		t.Errorf("port 443 listener = %+v", l)
	}
	if l, ok := want["[fd7a:115c:a1e0::2]:8081"]; !ok || l.Wildcard {
		t.Errorf("specific ULA listener = %+v", l)
	}
	for _, l := range tcp {
		if l.Bind == "[::1]" {
			t.Errorf("loopback listener must be filtered: %+v", l)
		}
		if l.Port == 81 {
			t.Errorf("non-LISTEN socket must be filtered: %+v", l)
		}
	}
	// UDP: only bound state 07, :: wildcard 546 kept; state 01 filtered.
	udp := ParseProcNet6(procUDP6Fixture, "udp", "07")
	if len(udp) != 1 || udp[0].Port != 546 || !udp[0].Wildcard || udp[0].Proto != "udp" || udp[0].Bind != "[::]" {
		t.Fatalf("udp listeners = %+v", udp)
	}
	// loopback UDP bound is filtered too.
	loopUDP := "sl local_address rem_address st\n0: 00000000000000000000000001000000:0035 00000000000000000000000000000000:0000 07\n"
	if l := ParseProcNet6(loopUDP, "udp", "07"); len(l) != 0 {
		t.Errorf("loopback udp should be filtered: %+v", l)
	}
}

func TestClassifyV6Scope(t *testing.T) {
	cases := []struct {
		addr string
		want string
	}{
		{"2001:db8::1", "global"},
		{"2001:db8:1::1", "global"},
		{"fd7a:115c:a1e0::2", "ula"},
		{"fc00::1", "ula"},
		{"fe80::1", "link_local"},
		{"::1", ""},
		{"::", ""},
		{"ff02::1", ""},
		{"::ffff:192.168.1.1", ""},
	}
	for _, c := range cases {
		a := netip.MustParseAddr(c.addr)
		if got := classifyV6Scope(a); got != c.want {
			t.Errorf("classify(%s) = %q, want %q", c.addr, got, c.want)
		}
	}
	// With zone attached.
	if got := classifyV6Scope(netip.MustParseAddr("fe80::1%eth0")); got != "link_local" {
		t.Errorf("zoned link-local = %q", got)
	}
}

func TestExposedRisk(t *testing.T) {
	wild := func(ports ...int) []V6Listener {
		out := []V6Listener{}
		for _, p := range ports {
			out = append(out, V6Listener{Proto: "tcp", Bind: "[::]", Port: p, Wildcard: true})
		}
		return out
	}
	if got := exposedRisk(false, wild(22, 80)); got != "none" {
		t.Errorf("no global => %q, want none", got)
	}
	if got := exposedRisk(true, nil); got != "low" {
		t.Errorf("no wildcard => %q, want low", got)
	}
	if got := exposedRisk(true, []V6Listener{{Proto: "tcp", Bind: "[2001:db8::1]", Port: 22}}); got != "low" {
		t.Errorf("specific bind only => %q, want low", got)
	}
	if got := exposedRisk(true, wild(9999)); got != "medium" {
		t.Errorf("non-sensitive wildcard => %q, want medium", got)
	}
	for _, p := range []int{22, 80, 443, 3389, 445, 2080, 18080} {
		if got := exposedRisk(true, wild(p)); got != "high" {
			t.Errorf("wildcard %d => %q, want high", p, got)
		}
	}
}

type fakeCollector struct {
	snap IPv6Snapshot
}

func (f fakeCollector) Collect(ctx context.Context) IPv6Snapshot { return f.snap }

func TestIPv6SnapshotStoreAndAPI(t *testing.T) {
	col := fakeCollector{snap: IPv6Snapshot{
		Available: true, CheckedAt: 1000,
		Host: IPv6Host{
			GlobalAvailable: true, GlobalIPs: []string{"2001:db8::10"},
			Addresses: []V6Address{{Iface: "enp7s0", Addr: "2001:db8::10", Scope: "global"}},
			Listening: []V6Listener{{Proto: "tcp", Bind: "[::]", Port: 22, Wildcard: true}}, ListeningWildcardCnt: 1,
		},
		Devices: []IPv6Device{{DeviceID: 1, Name: "pc", IP: "192.168.1.16", MAC: "aa:bb:cc:00:00:02",
			LinkLocal: []string{"fe80::2"}, Global: []string{"2001:db8::20"}, ULA: []string{}}},
		Summary: IPv6Summary{DevicesWithGlobal: 1, DevicesWithLinkLocal: 1, WildcardV6Listeners: 1, ExposedRisk: "high"},
		Notes:   []string{"internal only"}, Recommendations: []string{"rec"},
	}}
	svc, st, center := newTestMetrics(t, func(o *Options) { o.IPv6Collector = col })
	ctx := context.Background()
	events, cancel := center.Subscribe()
	defer cancel()
	// Latest with an empty table generates and stores a snapshot on the fly.
	snap, err := svc.IPv6().Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Available || snap.Summary.ExposedRisk != "high" || len(snap.Host.Listening) != 1 {
		t.Errorf("latest snapshot = %+v", snap)
	}
	select {
	case ev := <-events:
		if ev.Type != notify.EventMetrics {
			t.Errorf("event type = %q", ev.Type)
		}
		m, _ := ev.Payload.(map[string]any)
		if m["kind"] != "ipv6" {
			t.Errorf("payload = %v", ev.Payload)
		}
	default:
		t.Errorf("missing metrics SSE event")
	}
	var n int
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM ipv6_snapshots`).Scan(&n)
	if n != 1 {
		t.Fatalf("snapshots stored = %d", n)
	}
	// Second call reads from the DB (collector not invoked again: same ts).
	firstTS := snap.CheckedAt
	if firstTS == 0 {
		t.Fatalf("snapshot checked_at not set")
	}
	again, err := svc.IPv6().Latest(ctx)
	if err != nil || again.CheckedAt != firstTS || again.IntervalSec != 0 {
		t.Errorf("cached snapshot = %+v err=%v", again, err)
	}
	// Manual snapshot with a fresh timestamp stores a second row.
	col2 := fakeCollector{snap: IPv6Snapshot{Available: true, CheckedAt: 2000,
		Host:    IPv6Host{Addresses: []V6Address{}, GlobalIPs: []string{}, Listening: []V6Listener{}},
		Summary: IPv6Summary{ExposedRisk: "none"}}}
	svc.ipv6.collector = col2
	time.Sleep(1100 * time.Millisecond) // distinct unix second
	fresh, err := svc.IPv6().Snapshot(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.CheckedAt == firstTS || fresh.Host.Addresses == nil || fresh.Devices == nil || fresh.Host.Listening == nil {
		t.Errorf("fresh snapshot = %+v (first ts %d)", fresh, firstTS)
	}
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM ipv6_snapshots`).Scan(&n)
	if n != 2 {
		t.Fatalf("snapshots after manual = %d", n)
	}
	// Purge keeps the newest snapshot even when older than the cutoff.
	if err := st.InsertIPv6Snapshot(ctx, fresh.CheckedAt+10, `{"available":true}`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.PurgeIPv6SnapshotsBefore(ctx, fresh.CheckedAt+11); err != nil {
		t.Fatal(err)
	}
	_ = st.DB().QueryRow(`SELECT COUNT(*) FROM ipv6_snapshots`).Scan(&n)
	if n != 1 {
		t.Errorf("purge should keep newest: %d", n)
	}
	// JSON shape.
	b, _ := json.Marshal(snap)
	var raw map[string]any
	_ = json.Unmarshal(b, &raw)
	for _, k := range []string{"available", "reason", "checked_at", "interval_sec", "host", "devices", "neighbors_without_device", "summary", "notes", "recommendations"} {
		if _, ok := raw[k]; !ok {
			t.Errorf("ipv6 JSON missing %q", k)
		}
	}
	host := raw["host"].(map[string]any)
	for _, k := range []string{"global_available", "addresses", "global_ips", "listening", "listening_wildcard_count"} {
		if _, ok := host[k]; !ok {
			t.Errorf("host JSON missing %q", k)
		}
	}
	sum := raw["summary"].(map[string]any)
	for _, k := range []string{"devices_with_global", "devices_with_link_local", "wildcard_v6_listeners", "exposed_risk"} {
		if _, ok := sum[k]; !ok {
			t.Errorf("summary JSON missing %q", k)
		}
	}
}

func TestIPv6CollectorEndToEnd(t *testing.T) {
	st, err := openTestStore(t)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	gw, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:01", IP: "192.168.1.1", IsGateway: true, Online: true})
	pc, _ := st.UpsertDevice(ctx, scanner.Device{MAC: "aa:bb:cc:00:00:02", IP: "192.168.1.16", Online: true})
	col := &ipv6Collector{
		store:      st,
		procNetDir: "testdata",
		now:        func() time.Time { return time.Unix(1700000000, 0) },
		interval:   10 * time.Minute,
		listIfaces: func() ([]net.Interface, error) {
			return []net.Interface{{Name: "enp7s0"}, {Name: "tailscale0"}, {Name: "lo"}}, nil
		},
		ifaceAddrs: func(ifi net.Interface) ([]net.Addr, error) {
			switch ifi.Name {
			case "enp7s0":
				return []net.Addr{
					&net.IPNet{IP: net.ParseIP("192.168.1.59"), Mask: net.CIDRMask(24, 32)},
					&net.IPNet{IP: net.ParseIP("fe80::2fa:ff:fe00:1"), Mask: net.CIDRMask(64, 128)},
				}, nil
			case "tailscale0":
				return []net.Addr{
					&net.IPNet{IP: net.ParseIP("fd7a:115c:a1e0::2"), Mask: net.CIDRMask(128, 128)},
					&net.IPNet{IP: net.ParseIP("fe80::a1b2:c3d4:e5f6:7a8b"), Mask: net.CIDRMask(64, 128)},
				}, nil
			case "lo":
				return []net.Addr{&net.IPNet{IP: net.ParseIP("::1"), Mask: net.CIDRMask(128, 128)}}, nil
			}
			return nil, nil
		},
		listNeighs: func() ([]V6Neighbor, error) {
			return []V6Neighbor{
				{MAC: "aa:bb:cc:00:00:01", Addr: "fe80::1"},
				{MAC: "aa:bb:cc:00:00:02", Addr: "fe80::2"},
				{MAC: "aa:bb:cc:00:00:02", Addr: "2001:db8:1::20"},
				{MAC: "aa:bb:cc:00:00:99", Addr: "fe80::99"},
				{MAC: "aa:bb:cc:00:00:9a", Addr: "fd00::9a"},
				{MAC: "aa:bb:cc:00:00:9b", Addr: "fe80::9b", State: "FAILED"},
				{MAC: "00:00:00:00:00:00", Addr: "fe80::0"},
			}, nil
		},
		readProc: readFileInTestdata,
	}
	snap := col.Collect(ctx)
	if !snap.Available || snap.CheckedAt != 1700000000 || snap.IntervalSec != 600 {
		t.Fatalf("snapshot header = %+v", snap)
	}
	if snap.Host.GlobalAvailable || len(snap.Host.GlobalIPs) != 0 {
		t.Errorf("no global expected: %+v", snap.Host)
	}
	// Addresses: enp7s0 link_local, tailscale0 ula + link_local; ::1 and IPv4 excluded.
	scopes := map[string]string{}
	for _, a := range snap.Host.Addresses {
		scopes[a.Iface+"|"+a.Addr] = a.Scope
	}
	if scopes["enp7s0|fe80::2fa:ff:fe00:1"] != "link_local" || scopes["tailscale0|fd7a:115c:a1e0::2"] != "ula" {
		t.Errorf("addresses = %+v", snap.Host.Addresses)
	}
	if len(snap.Host.Addresses) != 3 {
		t.Errorf("address count = %d, want 3: %+v", len(snap.Host.Addresses), snap.Host.Addresses)
	}
	// Listening from testdata/proc fixtures.
	if len(snap.Host.Listening) != 5 || snap.Host.ListeningWildcardCnt != 4 {
		t.Errorf("listening = %d wildcard=%d: %+v", len(snap.Host.Listening), snap.Host.ListeningWildcardCnt, snap.Host.Listening)
	}
	// Devices matched by MAC.
	if len(snap.Devices) != 2 {
		t.Fatalf("devices = %+v", snap.Devices)
	}
	byID := map[int64]IPv6Device{}
	for _, d := range snap.Devices {
		byID[d.DeviceID] = d
	}
	if d := byID[gw.ID]; len(d.LinkLocal) != 1 || d.LinkLocal[0] != "fe80::1" || len(d.Global) != 0 {
		t.Errorf("gateway v6 = %+v", d)
	}
	if d := byID[pc.ID]; len(d.LinkLocal) != 1 || len(d.Global) != 1 || d.Global[0] != "2001:db8:1::20" || d.Name == "" {
		t.Errorf("pc v6 = %+v", d)
	}
	// Unmatched neighbors: 99 and 9a; zero MAC and FAILED state? FAILED is
	// still a resolved MAC with a link-local address, so it is reported too.
	miss := map[string]bool{}
	for _, n := range snap.NeighborsMiss {
		miss[n.MAC+"|"+n.Addr] = true
	}
	if !miss["aa:bb:cc:00:00:99|fe80::99"] || !miss["aa:bb:cc:00:00:9a|fd00::9a"] {
		t.Errorf("neighbors_without_device = %+v", snap.NeighborsMiss)
	}
	for _, n := range snap.NeighborsMiss {
		if n.MAC == "00:00:00:00:00:00" {
			t.Errorf("zero MAC leaked: %+v", n)
		}
	}
	// Summary: no global => risk none; device counts reflect link-local/global.
	if snap.Summary.ExposedRisk != "none" || snap.Summary.DevicesWithLinkLocal != 2 || snap.Summary.DevicesWithGlobal != 1 || snap.Summary.WildcardV6Listeners != 4 {
		t.Errorf("summary = %+v", snap.Summary)
	}
	if len(snap.Notes) == 0 || len(snap.Recommendations) == 0 {
		t.Errorf("notes/recs missing: %+v", snap)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [20]byte
	i := len(b)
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
