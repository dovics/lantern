package scanner

import (
	"net/netip"
	"testing"
)

func TestNormalizeMAC(t *testing.T) {
	cases := []struct {
		in, want string
		wantErr  bool
	}{
		{"AA:BB:CC:DD:EE:FF", "aa:bb:cc:dd:ee:ff", false},
		{"aa-bb-cc-dd-ee-ff", "aa:bb:cc:dd:ee:ff", false},
		{"aabb.ccdd.eeff", "aa:bb:cc:dd:ee:ff", false},
		{"AABBCCDDEEFF", "aa:bb:cc:dd:ee:ff", false},
		{"", "", false},
		{"zz:bb:cc:dd:ee:ff", "", true},
		{"aa:bb:cc", "", true},
	}
	for _, c := range cases {
		got, err := NormalizeMAC(c.in)
		if (err != nil) != c.wantErr {
			t.Errorf("NormalizeMAC(%q) err = %v, wantErr %v", c.in, err, c.wantErr)
			continue
		}
		if got != c.want {
			t.Errorf("NormalizeMAC(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestMACFlags(t *testing.T) {
	// 02:aa:bb:... is locally administered (U/L bit 1 set).
	if !IsLocallyAdministered("02:aa:bb:cc:dd:37") {
		t.Error("02:aa:bb:cc:dd:37 should be locally administered")
	}
	if IsLocallyAdministered("00:e0:fc:00:00:01") {
		t.Error("00:e0:fc:00:00:01 should be globally administered")
	}
	if !IsMulticastMAC("01:00:5e:00:00:fb") {
		t.Error("01:00:5e:... should be multicast")
	}
	if IsMulticastMAC("00:e0:fc:00:00:01") {
		t.Error("00:e0:fc:... should not be multicast")
	}
	if !IsBroadcastMAC("FF:FF:FF:FF:FF:FF") || !IsZeroMAC("00:00:00:00:00:00") {
		t.Error("broadcast/zero helpers failed")
	}
}

func TestIgnoredInterface(t *testing.T) {
	for _, name := range []string{"lo", "docker0", "br-35afc26ed4dd", "tailscale0", "veth1234", "virbr0", "zt0", "tun0", ""} {
		if !IgnoredInterface(name) {
			t.Errorf("IgnoredInterface(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"enp7s0", "eth0", "wlan0", "enx00e04c"} {
		if IgnoredInterface(name) {
			t.Errorf("IgnoredInterface(%q) = true, want false", name)
		}
	}
}

func TestIsIgnoredIPv4(t *testing.T) {
	for _, ip := range []string{"224.0.0.251", "239.255.255.250", "255.255.255.255", "0.0.0.0", "127.0.0.1", "169.254.1.1", "240.0.0.1"} {
		if !IsIgnoredIPv4(netip.MustParseAddr(ip)) {
			t.Errorf("%s should be ignored", ip)
		}
	}
	for _, ip := range []string{"192.168.1.1", "192.168.1.59", "10.0.0.5"} {
		if IsIgnoredIPv4(netip.MustParseAddr(ip)) {
			t.Errorf("%s should not be ignored", ip)
		}
	}
}

func TestParseProcNetRoute(t *testing.T) {
	content := `Iface	Destination	Gateway 	Flags	RefCnt	Use	Metric	Mask		MTU	Window	IRTT
enp7s0	00000000	0101A8C0	0003	0	0	100	00000000	0	0	0
docker0	000011AC	00000000	0001	0	0	0	0000FFFF	0	0	0
tailscale0	00000000	00000000	0001	0	0	500	00000000	0	0	0
`
	def, ok := ParseProcNetRoute(content)
	if !ok {
		t.Fatal("expected a default route")
	}
	if def.Interface != "enp7s0" || def.Gateway != "192.168.1.1" || def.Metric != 100 {
		t.Fatalf("unexpected default route: %+v", def)
	}
	if _, ok := ParseProcNetRoute("Iface\tDestination\n"); ok {
		t.Fatal("no default route expected")
	}
}

func TestBroadcastIPAndHostIPs(t *testing.T) {
	if got := BroadcastIP(netip.MustParsePrefix("192.168.1.59/24")).String(); got != "192.168.1.255" {
		t.Errorf("BroadcastIP = %s, want 192.168.1.255", got)
	}
	if got := BroadcastIP(netip.MustParsePrefix("10.1.2.3/30")).String(); got != "10.1.2.3" {
		t.Errorf("BroadcastIP /30 = %s", got)
	}
	hosts := HostIPs(netip.MustParsePrefix("192.168.1.0/24"))
	if len(hosts) != 254 || hosts[0].String() != "192.168.1.1" || hosts[253].String() != "192.168.1.254" {
		t.Errorf("HostIPs /24: len=%d first=%v last=%v", len(hosts), hosts[0], hosts[len(hosts)-1])
	}
	if h := HostIPs(netip.MustParsePrefix("192.168.1.18/31")); len(h) != 2 {
		t.Errorf("HostIPs /31 len=%d, want 2", len(h))
	}
	if h := HostIPs(netip.MustParsePrefix("192.168.1.18/32")); len(h) != 1 {
		t.Errorf("HostIPs /32 len=%d, want 1", len(h))
	}
}

func TestParseProcNetARP(t *testing.T) {
	content := `IP address       HW type     Flags       HW address            Mask     Device
192.168.1.1      0x1         0x2         00:e0:fc:00:00:01     *        enp7s0
192.168.1.103     0x1         0x0         00:00:00:00:00:00     *        enp7s0
192.168.1.128     0x1         0x6         00:03:93:00:00:01     *        enp7s0
224.0.0.22       0x1         0x2         01:00:5e:00:00:16     *        enp7s0
192.168.1.49     0x1         0x0         02:aa:bb:cc:dd:37     *        enp7s0
`
	got := ParseProcNetARP(content)
	if len(got) != 2 {
		t.Fatalf("ParseProcNetARP len = %d (%+v), want 2", len(got), got)
	}
	byIP := map[string]NeighborEntry{}
	for _, e := range got {
		byIP[e.IP] = e
	}
	if e := byIP["192.168.1.1"]; e.MAC != "00:e0:fc:00:00:01" || e.State != "REACHABLE" || !e.Reachable() {
		t.Errorf("gateway entry: %+v", e)
	}
	if e := byIP["192.168.1.128"]; e.MAC != "00:03:93:00:00:01" || e.State != "PERMANENT" {
		t.Errorf("permanent entry: %+v", e)
	}
	// Flags 0x0 is incomplete and 01:00:5e is multicast: both must be dropped.
	if _, ok := byIP["192.168.1.49"]; ok {
		t.Errorf("incomplete entry should be dropped: %+v", byIP["192.168.1.49"])
	}
	if _, ok := byIP["224.0.0.22"]; ok {
		t.Errorf("multicast entry should be dropped")
	}
}

func TestNormalizeNeighborState(t *testing.T) {
	cases := map[string]string{
		"0x0": "INCOMPLETE", "0x2": "REACHABLE", "0x6": "PERMANENT", "0x4": "PERMANENT",
		"REACHABLE": "REACHABLE", "stale": "STALE", "FAILED": "FAILED", "": "UNKNOWN",
	}
	for in, want := range cases {
		if got := NormalizeNeighborState(in); got != want {
			t.Errorf("NormalizeNeighborState(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNeighborTableProcFallback(t *testing.T) {
	tbl := &NeighborTable{ProcPath: "/proc/net/arp", UseProcOnly: true}
	// On a test host /proc/net/arp exists; if not, the error path is fine.
	if _, err := tbl.Read(""); err != nil {
		t.Logf("reading /proc/net/arp failed (acceptable on non-Linux): %v", err)
	}
}
