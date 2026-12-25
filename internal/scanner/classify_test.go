package scanner

import (
	"bytes"
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

func TestOUILookup(t *testing.T) {
	// Embedded database lookups.
	if v := LookupVendor("00:e0:fc:00:00:01"); !strings.Contains(strings.ToLower(v), "huawei") {
		t.Errorf("Huawei OUI lookup = %q", v)
	}
	if v := LookupVendor("00:03:93:00:00:01"); !strings.Contains(strings.ToLower(v), "apple") {
		t.Errorf("Apple OUI lookup = %q", v)
	}
	if v := LookupVendor("00:11:32:aa:bb:cc"); !strings.Contains(strings.ToLower(v), "synology") {
		t.Errorf("Synology OUI lookup = %q", v)
	}
	// Locally administered MACs are labeled randomized.
	if v := LookupVendor("02:aa:bb:cc:dd:37"); v != RandomMACVendor {
		t.Errorf("random MAC lookup = %q, want %q", v, RandomMACVendor)
	}
	if v := LookupVendor("zz"); v != "" {
		t.Errorf("invalid MAC lookup = %q", v)
	}
	if n := DefaultOUI.OUIEntryCount(); n < 10000 {
		t.Errorf("OUI entry count = %d, want >= 10000", n)
	}
}

func TestNewOUIFromReader(t *testing.T) {
	o, err := NewOUIFromReader(strings.NewReader("# comment\n04BBCC Example Corp\n112233445 Network Labs\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := o.Lookup("04:bb:cc:00:00:01"); got != "Example Corp" {
		t.Errorf("Lookup 24-bit = %q", got)
	}
	// 36-bit assignment takes priority.
	if got := o.Lookup("11:22:33:44:55:66"); got != "Network Labs" {
		t.Errorf("Lookup 36-bit = %q", got)
	}
	if IsLocallyAdministered("04:bb:cc:00:00:01") {
		t.Error("04:bb:cc should not be locally administered")
	}
}

func TestInferType(t *testing.T) {
	cases := []struct {
		name     string
		gateway  bool
		hostname string
		vendor   string
		services []string
		want     DeviceType
	}{
		{"gateway", true, "anything", "Huawei", nil, TypeRouter},
		{"printer service", false, "", "HP", []string{"ipp"}, TypePrinter},
		{"printer vendor", false, "HP LaserJet", "HP", nil, TypePrinter},
		{"nas service", false, "", "", []string{"smb"}, TypeNAS},
		{"nas vendor", false, "diskstation", "Synology", nil, TypeNAS},
		{"iphone", false, "iPhone", "Apple", nil, TypePhone},
		{"companion", false, "", "Apple", []string{"companion-link"}, TypePhone},
		{"laptop", false, "workstation", "Dell", nil, TypeComputer},
		{"workstation svc", false, "somehost", "Apple", []string{"workstation"}, TypeComputer},
		{"chromecast", false, "Chromecast", "Google", []string{"googlecast"}, TypeIoT},
		{"bravia", false, "bravia", "Sony", nil, TypeIoT},
		{"random phone", false, "Galaxy-S23", "随机 MAC", []string{"rdlink"}, TypePhone},
		{"unknown", false, "", "", nil, TypeUnknown},
	}
	for _, c := range cases {
		if got := InferType(c.gateway, c.hostname, c.vendor, c.services); got != c.want {
			t.Errorf("%s: InferType = %q, want %q", c.name, got, c.want)
		}
	}
}

func TestMergeServices(t *testing.T) {
	got := MergeServices([]string{"smb", "AirPlay"}, []string{"airplay", "ipp", ""})
	want := []string{"smb", "AirPlay", "ipp"}
	if len(got) != len(want) {
		t.Fatalf("MergeServices = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("MergeServices[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestMagicPacket(t *testing.T) {
	pkt, err := BuildMagicPacket("AA:BB:CC:DD:EE:FF")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkt) != 102 {
		t.Fatalf("magic packet length = %d, want 102", len(pkt))
	}
	for i := 0; i < 6; i++ {
		if pkt[i] != 0xff {
			t.Fatalf("header byte %d = %x", i, pkt[i])
		}
	}
	for rep := 0; rep < 16; rep++ {
		off := 6 + rep*6
		want := []byte{0xaa, 0xbb, 0xcc, 0xdd, 0xee, 0xff}
		if !bytes.Equal(pkt[off:off+6], want) {
			t.Fatalf("repeat %d = %x", rep, pkt[off:off+6])
		}
	}
	if _, err := BuildMagicPacket("not-a-mac"); err == nil {
		t.Error("expected error for invalid MAC")
	}
	if _, err := BuildMagicPacket("ff:ff:ff:ff:ff:ff"); err == nil {
		t.Error("expected error for broadcast MAC")
	}
	if _, err := BuildMagicPacket("01:00:5e:00:00:fb"); err == nil {
		t.Error("expected error for multicast MAC")
	}
}

func TestWOLSenderSendsToLoopback(t *testing.T) {
	// Verify the UDP magic packet actually leaves: listen on a local UDP port
	// and point the sender at it.
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	port := pc.LocalAddr().(*net.UDPAddr).Port
	sender := &WOLSender{Port: port, BroadcastTargets: []string{"127.0.0.1"}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sent, err := sender.Wake(ctx, "aa:bb:cc:dd:ee:01")
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 1 {
		t.Fatalf("sent = %v", sent)
	}
	_ = pc.SetReadDeadline(time.Now().Add(time.Second))
	buf := make([]byte, 256)
	n, _, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("read magic packet: %v", err)
	}
	pkt, _ := BuildMagicPacket("aa:bb:cc:dd:ee:01")
	if !bytes.Equal(buf[:n], pkt) {
		t.Errorf("received packet does not match magic packet (%d bytes)", n)
	}
}

func TestWOLSenderDefaultTargets(t *testing.T) {
	info := InterfaceInfo{Name: "enp7s0", IP: "192.168.1.59", Broadcast: "192.168.1.255"}
	targets := DefaultBroadcastTargets(info)
	if len(targets) != 2 || targets[0] != "255.255.255.255" || targets[1] != "192.168.1.255" {
		t.Errorf("targets = %v", targets)
	}
}

func TestParseTCPPorts(t *testing.T) {
	ports, err := ParseTCPPorts("80, 443,22,80,62078")
	if err != nil {
		t.Fatal(err)
	}
	if len(ports) != 4 || ports[0] != 80 || ports[1] != 443 || ports[2] != 22 || ports[3] != 62078 {
		t.Errorf("ports = %v", ports)
	}
	if _, err := ParseTCPPorts("80,70000"); err == nil {
		t.Error("expected error for out-of-range port")
	}
	if got, _ := ParseTCPPorts(""); len(got) != 0 {
		t.Errorf("empty parse = %v", got)
	}
}

func TestTCPProber(t *testing.T) {
	// A listening TCP port is detected as online.
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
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
			c.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	prober := NewTCPProber([]int{port})
	prober.Timeout = 300 * time.Millisecond
	res, err := prober.Probe(context.Background(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Online || res.Method != "tcp" {
		t.Errorf("TCP probe on listening port: %+v", res)
	}

	// Closed port: offline, no error.
	closedLn, _ := net.Listen("tcp4", "127.0.0.1:0")
	closedPort := closedLn.Addr().(*net.TCPAddr).Port
	closedLn.Close()
	p2 := NewTCPProber([]int{closedPort})
	p2.Timeout = 200 * time.Millisecond
	res, err = p2.Probe(context.Background(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Online {
		t.Errorf("TCP probe on closed port reported online")
	}
}

func TestMultiProberDoesNotPanicWithoutProbers(t *testing.T) {
	m := &MultiProber{}
	res, err := m.Probe(context.Background(), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Online || res.IP != "127.0.0.1" {
		t.Errorf("unexpected result: %+v", res)
	}
}

func TestInferTailnetType(t *testing.T) {
	cases := []struct {
		osName, host string
		want         DeviceType
	}{
		{"iOS", "localhost", TypePhone},
		{"iPadOS", "ipad", TypePhone},
		{"android", "pixel", TypePhone},
		{"macOS", "我的MacBook Air", TypeComputer},
		{"windows", "Desktop", TypeComputer},
		{"linux", "dev-tm1604", TypeComputer},
		{"", "printer", TypePrinter},
		{"", "", TypeComputer},
	}
	for _, c := range cases {
		if got := InferTailnetType(c.osName, c.host); got != c.want {
			t.Errorf("InferTailnetType(%q, %q) = %q, want %q", c.osName, c.host, got, c.want)
		}
	}
}
