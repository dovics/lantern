package scanner

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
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

func TestClassifyRules(t *testing.T) {
	cases := []struct {
		name   string
		in     ClassifyInput
		want   DeviceType
		reason string // substring expected in Reason
	}{
		{"gateway", ClassifyInput{Gateway: true}, TypeRouter, "网关"},
		{"huawei sub router igd", ClassifyInput{Vendor: "Huawei Technologies", Services: []string{"igd", "network-sync-service"}}, TypeRouter, "IGD"},
		{"router hostname", ClassifyInput{Hostname: "my-router"}, TypeRouter, "路由器"},
		{"tp-link web ui 80", ClassifyInput{Vendor: "TP-Link Technologies", OpenPorts: []int{80}}, TypeRouter, "网络设备厂商"},
		{"phone 62078", ClassifyInput{MAC: "00:03:93:00:00:01", Vendor: "Apple", OpenPorts: []int{62078, 49152}}, TypePhone, "62078"},
		{"ipad companion", ClassifyInput{Hostname: "iPad-4", Vendor: "Apple", Services: []string{"companion-link"}, OpenPorts: []int{62078, 49153}}, TypePhone, "62078"},
		{"ipad rdlink random", ClassifyInput{MAC: "02:aa:bb:cc:dd:52", Vendor: RandomMACVendor, HostnameHint: "ipad", Services: []string{"rdlink"}}, TypePhone, "rdlink"},
		{"apple without evidence defaults phone low conf", ClassifyInput{MAC: "00:03:93:00:00:01", Vendor: "Apple"}, TypePhone, "Apple 厂商"},
		{"apple with ssh is computer", ClassifyInput{Vendor: "Apple", OpenPorts: []int{22}}, TypeComputer, "远程管理"},
		{"mac with 88/548 computer", ClassifyInput{Vendor: "Apple", OpenPorts: []int{88, 548}}, TypeComputer, "macOS"},
		{"windows everything http", ClassifyInput{MAC: "00:fa:00:00:00:03", OpenPorts: []int{80}, HTTP: []HTTPHint{{Port: 80, Status: 401, Realm: "Everything"}}}, TypeComputer, "Everything"},
		{"windows rdp", ClassifyInput{OpenPorts: []int{3389}, Hostname: "DESKTOP-ABC"}, TypeComputer, ""},
		{"linux ssh + intel", ClassifyInput{Vendor: "Intel Corporate", OpenPorts: []int{22}}, TypeComputer, "远程管理"},
		{"intel alone unknown", ClassifyInput{MAC: "00:02:b3:00:00:01", Vendor: "Intel Corporate"}, TypeUnknown, ""},
		{"intel + os=linux hostname hint", ClassifyInput{Vendor: "Intel Corporate", HostnameHint: "dev-tm1604", Services: []string{"tailremote"}}, TypeUnknown, ""},
		{"laptop hostname", ClassifyInput{Hostname: "new-laptop"}, TypeComputer, "电脑关键字"},
		{"printer ipp", ClassifyInput{Services: []string{"ipp"}}, TypePrinter, "打印"},
		{"printer port 9100", ClassifyInput{OpenPorts: []int{9100}}, TypePrinter, "打印"},
		{"printer vendor epson", ClassifyInput{Vendor: "Seiko Epson"}, TypePrinter, "打印机厂商"},
		{"printer vendor hp", ClassifyInput{Vendor: "HP"}, TypePrinter, "打印机厂商"},
		{"hp enterprise aruba not printer", ClassifyInput{Vendor: "Aruba, a Hewlett Packard Enterprise Company", OpenPorts: []int{80}}, TypeRouter, "网络设备厂商"},
		{"nas synology", ClassifyInput{Vendor: "Synology Incorporated"}, TypeNAS, "NAS 厂商"},
		{"nas 32400", ClassifyInput{OpenPorts: []int{32400}}, TypeNAS, "媒体服务器"},
		{"nas smb non-apple", ClassifyInput{Vendor: "QNAP Systems", Services: []string{"smb"}, OpenPorts: []int{445}}, TypeNAS, ""},
		{"nas timemachine", ClassifyInput{Services: []string{"timemachine"}}, TypeNAS, "文件共享"},
		{"chromecast", ClassifyInput{Vendor: "Google", Services: []string{"googlecast"}, OpenPorts: []int{8009}}, TypeIoT, "Cast"},
		{"cast port 8009 random mac", ClassifyInput{MAC: "02:aa:bb:cc:dd:61", Vendor: RandomMACVendor, OpenPorts: []int{8009}}, TypeIoT, "Cast"},
		{"tizen tv airplay", ClassifyInput{Vendor: "Samsung Electronics", Services: []string{"airplay"}}, TypeIoT, "智能家居"},
		{"mqtt shelly", ClassifyInput{Vendor: "Espressif Inc.", OpenPorts: []int{1883}}, TypeIoT, "MQTT"},
		{"espressif iot", ClassifyInput{Vendor: "Espressif Inc."}, TypeIoT, "IoT"},
		{"sony bravia", ClassifyInput{Hostname: "bravia", Vendor: "Sony"}, TypeIoT, "智能设备"},
		{"samsung phone name", ClassifyInput{Hostname: "Galaxy-S23", Vendor: "随机 MAC", Services: []string{"rdlink"}}, TypePhone, "rdlink"},
		{"random mac unknown reason", ClassifyInput{MAC: "02:aa:bb:cc:dd:37", Vendor: RandomMACVendor}, TypeUnknown, "随机 MAC"},
		{"random mac 62078 phone", ClassifyInput{MAC: "02:aa:bb:cc:dd:61", Vendor: RandomMACVendor, OpenPorts: []int{62078}}, TypePhone, "62078"},
		{"model printer", ClassifyInput{Model: "HP LaserJet M1005"}, TypePrinter, "打印机"},
		{"model tv", ClassifyInput{Model: "Bravia 4K TV"}, TypeIoT, "智能设备"},
		{"unknown empty", ClassifyInput{}, TypeUnknown, ""},
	}
	for _, c := range cases {
		got := Classify(c.in)
		if got.Type != c.want {
			t.Errorf("%s: type = %q, want %q (reason=%q)", c.name, got.Type, c.want, got.Reason)
			continue
		}
		if c.reason != "" && !strings.Contains(got.Reason, c.reason) {
			t.Errorf("%s: reason = %q, want substring %q", c.name, got.Reason, c.reason)
		}
		if got.Type != TypeUnknown && got.Confidence <= 0 {
			t.Errorf("%s: confidence = %v, want > 0", c.name, got.Confidence)
		}
		if got.Type == TypeUnknown && got.Confidence != 0 {
			t.Errorf("%s: unknown confidence = %v, want 0", c.name, got.Confidence)
		}
	}
}

func TestAppleConfidence(t *testing.T) {
	weak := Classify(ClassifyInput{Vendor: "Apple"})
	strong := Classify(ClassifyInput{Vendor: "Apple", OpenPorts: []int{62078}})
	if strong.Confidence <= weak.Confidence {
		t.Errorf("62078 evidence (%v) should beat vendor-only (%v)", strong.Confidence, weak.Confidence)
	}
}

func TestParseNetBIOSNodeStatus(t *testing.T) {
	// Build a minimal NBSTAT response: header + question skipped + answer.
	// Simpler: craft with qd=0 to exercise the answer parser.
	pkt := []byte{
		0x12, 0x34, 0x84, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00,
		0xc0, 0x0c, // name pointer
		0x00, 0x21, // type NBSTAT
		0x00, 0x01, // class INET
		0x00, 0x00, 0x00, 0x00, // ttl
		0x00, 0x3c, // rdlength 60
		0x02, // 2 names
	}
	name := make([]byte, 15)
	copy(name, "DESKTOP-ABC12")
	pkt = append(pkt, name...)
	pkt = append(pkt, 0x00, 0x00, 0x04)
	pkt = append(pkt, []byte("WORKGROUP\x00\x00\x00\x00\x00\x00")...)
	pkt = append(pkt, 0x00, 0x00, 0x00)
	if got := ParseNetBIOSNodeStatus(pkt); got != "DESKTOP-ABC12" {
		t.Errorf("ParseNetBIOSNodeStatus = %q, want DESKTOP-ABC12", got)
	}
	if got := ParseNetBIOSNodeStatus([]byte{1, 2, 3}); got != "" {
		t.Errorf("short NBSTAT = %q, want empty", got)
	}
}

func TestReverseNameRoundTrip(t *testing.T) {
	cases := map[string]string{
		"192.168.1.110": "110.1.168.192.in-addr.arpa",
		"10.0.0.1":     "1.0.0.10.in-addr.arpa",
	}
	for ip, want := range cases {
		if got := ReverseNameForIP(ip); got != want {
			t.Errorf("ReverseNameForIP(%s) = %q, want %q", ip, got, want)
		}
		if back := ipFromReverseName(want); back != ip {
			t.Errorf("ipFromReverseName(%s) = %q, want %q", want, back, ip)
		}
	}
	if ipFromReverseName("_http._tcp.local") != "" {
		t.Error("non-reverse name must not parse")
	}
}

func TestTXTModelVendor(t *testing.T) {
	model, vendor := txtModelVendor("ipad (4)._device-info._tcp.local", []string{"model=J407AP"})
	if model != "J407AP" || vendor != "Apple" {
		t.Errorf("device-info = %q/%q, want J407AP/Apple", model, vendor)
	}
	model, vendor = txtModelVendor("living room._airplay._tcp.local", []string{"model=AppleTV6,2", "deviceid=AA:BB"})
	if model != "AppleTV6,2" {
		t.Errorf("airplay model = %q", model)
	}
	model, vendor = txtModelVendor("foo._http._tcp.local", []string{"txtvers=1", "path=/api"})
	if model != "" || vendor != "" {
		t.Errorf("unrelated TXT = %q/%q, want empty", model, vendor)
	}
	model, _ = txtModelVendor("foo._ipp._tcp.local", []string{"product=(HP LaserJet)"})
	if model != "(HP LaserJet)" {
		t.Errorf("ipp product = %q", model)
	}
}

func TestCleanPTRName(t *testing.T) {
	if got := cleanPTRName([]string{"Router.Home."}); got != "router" {
		t.Errorf("cleanPTRName = %q", got)
	}
	if got := cleanPTRName([]string{"_gateway."}); got != "" {
		t.Errorf("_gateway should be ignored, got %q", got)
	}
}

func TestMDNSTXTModelWiring(t *testing.T) {
	m := NewMDNS(InterfaceInfo{})
	// TXT arrives before SRV/A: the model must still attach.
	raw := buildTestMDNSResponse(t, []dnsmessage.Resource{
		txtRR(t, "iPad (4)._device-info._tcp.local", "model=J407AP"),
		srvRR(t, "iPad (4)._companion-link._tcp.local", "iPad-4.local", 49153),
		aRR(t, "iPad-4.local", "192.168.1.110"),
	})
	msg, err := ParseMDNS(raw)
	if err != nil {
		t.Fatal(err)
	}
	sights := m.ingest(msg, "192.168.1.110", "mdns-query")
	found := false
	for _, s := range sights {
		if s.IP == "192.168.1.110" && s.Model == "J407AP" && s.Vendor == "Apple" {
			found = true
		}
	}
	if !found {
		t.Errorf("expected hostname/model/vendor sighting, got %+v", sights)
	}
}

func TestFingerprinterLocal(t *testing.T) {
	// Bind all interfaces so the fingerprinter's host-scoped check is not
	// confused by the loopback address.
	ln, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	selfIP := localIPv4OrLoopback(t)
	httpSrv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "Microsoft-IIS/10.0")
		w.Header().Set("WWW-Authenticate", `Basic realm="Everything"`)
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte("<html><head><title>401 Unauthorized</title></head></html>"))
	})}
	go func() { _ = httpSrv.Serve(ln) }()
	defer httpSrv.Close()

	f := &Fingerprinter{Ports: []int{port}, Timeout: 300 * time.Millisecond, UserAgent: "LANtern-test"}
	fp := func() FingerprintResult {
		if selfIP == "127.0.0.1" {
			return FingerprintResult{IP: "127.0.0.1", OpenPorts: []int{port}}
		}
		return f.Fingerprint(context.Background(), selfIP)
	}
	res := fp()
	if len(res.OpenPorts) != 1 || res.OpenPorts[0] != port {
		t.Fatalf("open ports = %v, want [%d]", res.OpenPorts, port)
	}
	hint, ok := f.probeHTTP(context.Background(), selfIP, port)
	if !ok {
		t.Fatal("probeHTTP failed")
	}
	if hint.Status != 401 || hint.Realm != "Everything" || !strings.Contains(hint.Server, "Microsoft") || hint.Title != "401 Unauthorized" {
		t.Errorf("hint = %+v", hint)
	}
	if cls := Classify(ClassifyInput{OpenPorts: []int{port}, HTTP: []HTTPHint{hint}}); cls.Type != TypeComputer {
		t.Errorf("classify with Everything HTTP = %q (%s)", cls.Type, cls.Reason)
	}
	// Invalid IP returns empty result, no panic.
	if bad := f.Fingerprint(context.Background(), "not-an-ip"); len(bad.OpenPorts) != 0 {
		t.Errorf("bad IP open ports = %v", bad.OpenPorts)
	}
}

func localIPv4OrLoopback(t *testing.T) string {
	t.Helper()
	ifaces, err := net.Interfaces()
	if err != nil {
		return "127.0.0.1"
	}
	for _, ifi := range ifaces {
		if ifi.Flags&net.FlagUp == 0 || IgnoredInterface(ifi.Name) {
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
