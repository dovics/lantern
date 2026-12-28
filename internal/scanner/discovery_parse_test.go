package scanner

import (
	"encoding/binary"
	"net/netip"
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// buildTestMDNSResponse packs a DNS response with the given records for tests.
func buildTestMDNSResponse(t *testing.T, answers []dnsmessage.Resource) []byte {
	t.Helper()
	msg := dnsmessage.Message{
		Header:  dnsmessage.Header{ID: 0, Response: true, Authoritative: true},
		Answers: answers,
	}
	raw, err := msg.Pack()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func ptrRR(t *testing.T, name, ptr string) dnsmessage.Resource {
	t.Helper()
	n, err := dnsmessage.NewName(fqdn(name))
	if err != nil {
		t.Fatal(err)
	}
	p, err := dnsmessage.NewName(fqdn(ptr))
	if err != nil {
		t.Fatal(err)
	}
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: n, Class: dnsmessage.ClassINET, TTL: 120},
		Body:   &dnsmessage.PTRResource{PTR: p},
	}
}

func srvRR(t *testing.T, name, target string, port uint16) dnsmessage.Resource {
	t.Helper()
	n, err := dnsmessage.NewName(fqdn(name))
	if err != nil {
		t.Fatal(err)
	}
	tg, err := dnsmessage.NewName(fqdn(target))
	if err != nil {
		t.Fatal(err)
	}
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: n, Class: dnsmessage.ClassINET, TTL: 120},
		Body:   &dnsmessage.SRVResource{Priority: 0, Weight: 0, Port: port, Target: tg},
	}
}

func txtRR(t *testing.T, name string, txt ...string) dnsmessage.Resource {
	t.Helper()
	n, err := dnsmessage.NewName(fqdn(name))
	if err != nil {
		t.Fatal(err)
	}
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: n, Class: dnsmessage.ClassINET, TTL: 4500},
		Body:   &dnsmessage.TXTResource{TXT: txt},
	}
}

func aRR(t *testing.T, name, ip string) dnsmessage.Resource {
	t.Helper()
	n, err := dnsmessage.NewName(fqdn(name))
	if err != nil {
		t.Fatal(err)
	}
	addr := netip.MustParseAddr(ip).As4()
	return dnsmessage.Resource{
		Header: dnsmessage.ResourceHeader{Name: n, Class: dnsmessage.ClassINET, TTL: 120},
		Body:   &dnsmessage.AResource{A: addr},
	}
}

func TestParseMDNS(t *testing.T) {
	raw := buildTestMDNSResponse(t, []dnsmessage.Resource{
		ptrRR(t, "_services._dns-sd._udp.local", "_http._tcp.local"),
		ptrRR(t, "_airplay._tcp.local", "Living Room._airplay._tcp.local"),
		srvRR(t, "Living Room._airplay._tcp.local", "Living-Room.local", 7000),
		txtRR(t, "Living Room._airplay._tcp.local", "model=AppleTV6,2", "deviceid=AA:BB:CC:DD:EE:FF"),
		aRR(t, "Living-Room.local", "192.168.1.95"),
	})
	msg, err := ParseMDNS(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !msg.Response {
		t.Error("expected Response=true")
	}
	if len(msg.Records) < 5 {
		t.Fatalf("records = %d, want >= 5", len(msg.Records))
	}
	var sawSRV, sawA, sawTXT bool
	for _, r := range msg.Records {
		switch r.Type {
		case RecordSRV:
			sawSRV = true
			if r.Name != "living room._airplay._tcp.local" || r.SRV == nil || r.SRV.Port != 7000 || r.SRV.Target != "living-room.local" {
				t.Errorf("SRV record: %+v", r)
			}
		case RecordA:
			sawA = true
			if r.A != "192.168.1.95" {
				t.Errorf("A record: %+v", r)
			}
		case RecordTXT:
			sawTXT = true
			if len(r.TXT) != 2 || r.TXT[0] != "model=AppleTV6,2" {
				t.Errorf("TXT record: %+v", r)
			}
		}
	}
	if !sawSRV || !sawA || !sawTXT {
		t.Errorf("missing record types: srv=%v a=%v txt=%v", sawSRV, sawA, sawTXT)
	}
	// Malformed input is rejected gracefully (short packets error; truncated
	// question sections yield an empty partial message without panicking).
	if _, err := ParseMDNS([]byte{1, 2, 3}); err == nil {
		t.Error("expected error for short packet")
	}
	if partial, _ := ParseMDNS([]byte{0, 0, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0x05, 'a'}); partial != nil && len(partial.Records) != 0 {
		t.Errorf("truncated packet should carry no records: %+v", partial)
	}
}

func TestBuildMDNSQueryRoundTrip(t *testing.T) {
	raw, err := BuildMDNSQuery(0, []string{"_http._tcp.local"}, dnsmessage.TypePTR, false)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := ParseMDNS(raw)
	if err != nil {
		t.Fatal(err)
	}
	if msg.Response {
		t.Error("query must not have QR set")
	}
	if len(msg.Questions) != 1 || msg.Questions[0].Name != "_http._tcp.local" || msg.Questions[0].Type != "PTR" {
		t.Errorf("questions = %+v", msg.Questions)
	}
	// Unicast bit flips the top bit of QCLASS.
	uraw, err := BuildMDNSQuery(0, []string{"_http._tcp.local"}, dnsmessage.TypePTR, true)
	if err != nil {
		t.Fatal(err)
	}
	clsb := binary.BigEndian.Uint16(uraw[len(uraw)-2:])
	if clsb&0x8000 == 0 {
		t.Errorf("QU bit not set in QCLASS: %x", uraw)
	}
	qtype := binary.BigEndian.Uint16(uraw[len(uraw)-4 : len(uraw)-2])
	if qtype != uint16(dnsmessage.TypePTR) {
		t.Errorf("QTYPE corrupted by QU bit: %d, want PTR(12)", qtype)
	}
}

func TestServiceHelpers(t *testing.T) {
	if got := ServiceTypeFromInstance("Living Room._airplay._tcp.local"); got != "_airplay._tcp.local" {
		t.Errorf("ServiceTypeFromInstance = %q", got)
	}
	if got := ServiceTypeFromInstance("plainhost"); got != "" {
		t.Errorf("ServiceTypeFromInstance(plainhost) = %q", got)
	}
	if got := ServiceLabel("_airplay._tcp.local."); got != "airplay" {
		t.Errorf("ServiceLabel = %q", got)
	}
	if got := ServiceLabel("_companion-link._tcp.local."); got != "companion-link" {
		t.Errorf("ServiceLabel = %q", got)
	}
	if got := ServiceLabel("_services._dns-sd._udp.local."); got != "" {
		t.Errorf("meta service label = %q, want empty", got)
	}
	m := TXTMap([]string{"model=AppleTV6,2", "flag", "KEY=value"})
	if m["model"] != "AppleTV6,2" || m["key"] != "value" {
		t.Errorf("TXTMap = %v", m)
	}
	if _, ok := m["flag"]; !ok {
		t.Errorf("bare TXT key missing: %v", m)
	}
}

func TestMDNSIngestCorrelatesSRVTXTAndA(t *testing.T) {
	m := NewMDNS(InterfaceInfo{})
	// Message 1: PTR + SRV + TXT arrives from the device itself.
	raw := buildTestMDNSResponse(t, []dnsmessage.Resource{
		ptrRR(t, "_airplay._tcp.local", "Living Room._airplay._tcp.local"),
		srvRR(t, "Living Room._airplay._tcp.local", "Living-Room.local", 7000),
		txtRR(t, "Living Room._airplay._tcp.local", "model=AppleTV6,2"),
	})
	msg, err := ParseMDNS(raw)
	if err != nil {
		t.Fatal(err)
	}
	m.ingest(msg, "192.168.1.95", "mdns-passive")
	// Message 2: A record for the SRV target.
	raw2 := buildTestMDNSResponse(t, []dnsmessage.Resource{
		aRR(t, "Living-Room.local", "192.168.1.95"),
	})
	msg2, _ := ParseMDNS(raw2)
	sights := m.ingest(msg2, "192.168.1.95", "mdns-passive")
	if len(sights) == 0 {
		t.Fatal("expected a sighting after A record")
	}
	var found bool
	for _, s := range sights {
		if s.IP == "192.168.1.95" {
			found = true
			if s.Hostname != "living-room" {
				t.Errorf("hostname = %q, want living-room", s.Hostname)
			}
			hasAirplay := false
			for _, svc := range s.Services {
				if svc == "airplay" {
					hasAirplay = true
				}
			}
			if !hasAirplay {
				t.Errorf("services = %v, want airplay", s.Services)
			}
		}
	}
	if !found {
		t.Errorf("sighting for 192.168.1.95 not found: %+v", sights)
	}
}

func TestSSDPParse(t *testing.T) {
	resp := "HTTP/1.1 200 OK\r\nCACHE-CONTROL: max-age=120\r\nST: urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\nUSN: uuid:00000000-0000-4000-8000-000000000001::urn:schemas-upnp-org:device:InternetGatewayDevice:1\r\nLOCATION: http://192.168.1.1:49652/49652gatedesc.xml\r\nSERVER: Linux UPnP/1.0 Huawei-IGD\r\n\r\n"
	got, ok := ParseSSDPMessage([]byte(resp))
	if !ok {
		t.Fatal("expected a parsed SSDP response")
	}
	if got.IsNotify || got.Status != 200 || got.ST != "urn:schemas-upnp-org:device:InternetGatewayDevice:1" {
		t.Errorf("parsed: %+v", got)
	}
	if got.Location != "http://192.168.1.1:49652/49652gatedesc.xml" {
		t.Errorf("location = %q", got.Location)
	}
	if got.MaxAge != "max-age=120" {
		t.Errorf("cache-control = %q", got.MaxAge)
	}
	// NOTIFY format.
	notify := "NOTIFY * HTTP/1.1\r\nNT: upnp:rootdevice\r\nUSN: uuid:abc::upnp:rootdevice\r\nLOCATION: http://192.168.1.17:37443/upnpap.xml\r\n\r\n"
	got, ok = ParseSSDPMessage([]byte(notify))
	if !ok || !got.IsNotify || got.ST != "upnp:rootdevice" {
		t.Errorf("notify parse: %+v ok=%v", got, ok)
	}
	// Client M-SEARCH requests are ignored.
	if _, ok := ParseSSDPMessage([]byte("M-SEARCH * HTTP/1.1\r\nHOST: 239.255.255.250:1900\r\n\r\n")); ok {
		t.Error("M-SEARCH must not parse as a response")
	}
	if _, ok := ParseSSDPMessage([]byte("garbage")); ok {
		t.Error("garbage must not parse")
	}
}

func TestBuildMSearch(t *testing.T) {
	raw := string(BuildMSearch("ssdp:all", 2))
	for _, want := range []string{"M-SEARCH * HTTP/1.1\r\n", "HOST: 239.255.255.250:1900\r\n", `MAN: "ssdp:discover"`, "MX: 2\r\n", "ST: ssdp:all\r\n"} {
		if !contains(raw, want) {
			t.Errorf("M-SEARCH missing %q: %q", want, raw)
		}
	}
}

func TestUPnPDescriptionParse(t *testing.T) {
	xml := `<?xml version="1.0"?>
<root xmlns="urn:schemas-upnp-org:device-1-0">
  <device>
    <deviceType>urn:schemas-upnp-org:device:InternetGatewayDevice:1</deviceType>
    <friendlyName>Huawei IGD</friendlyName>
    <manufacturer>Huawei</manufacturer>
    <modelDescription>Huawei EchoLife Series</modelDescription>
    <modelName>EchoLife</modelName>
    <UDN>uuid:00000000-0000-4000-8000-000000000001</UDN>
    <deviceList>
      <device>
        <deviceType>urn:schemas-upnp-org:device:WANDevice:1</deviceType>
        <serviceList>
          <service>
            <serviceType>urn:schemas-upnp-org:service:WANCommonInterfaceConfig:1</serviceType>
          </service>
        </serviceList>
        <deviceList>
          <device>
            <deviceType>urn:schemas-upnp-org:device:WANConnectionDevice:1</deviceType>
            <serviceList>
              <service>
                <serviceType>urn:schemas-upnp-org:service:WANIPConnection:1</serviceType>
              </service>
            </serviceList>
          </device>
        </deviceList>
      </device>
    </deviceList>
  </device>
</root>`
	d, err := ParseUPnPDeviceDescription([]byte(xml))
	if err != nil {
		t.Fatal(err)
	}
	if d.FriendlyName != "Huawei IGD" || d.Manufacturer != "Huawei" || d.ModelDescription != "Huawei EchoLife Series" {
		t.Errorf("desc: %+v", d)
	}
	if !d.IsIGD {
		t.Error("expected IsIGD")
	}
	if len(d.Services) != 2 {
		t.Errorf("services = %v", d.Services)
	}
	if _, err := ParseUPnPDeviceDescription([]byte("<not-xml")); err == nil {
		t.Error("expected XML error")
	}
}

func TestSSDPURNLabel(t *testing.T) {
	cases := map[string]string{
		"urn:schemas-upnp-org:device:InternetGatewayDevice:1":     "igd",
		"urn:schemas-upnp-org:service:WANIPConnection:1":          "wan-ip-connection",
		"urn:schemas-upnp-org:service:Layer3Forwarding:1":         "layer3-forwarding",
		"urn:schemas-upnp-org:service:WANCommonInterfaceConfig:1": "",
		"upnp:rootdevice": "",
		"uuid:00000000-0000-4000-8000-000000000001": "",
	}
	for urn, want := range cases {
		if got := SSDPURNLabel(urn); got != want {
			t.Errorf("SSDPURNLabel(%q) = %q, want %q", urn, got, want)
		}
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (len(sub) == 0 || indexOf(s, sub) >= 0)
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func TestBuildMDNSQueryQUAllQuestions(t *testing.T) {
	raw, err := BuildMDNSQueryQU([]string{"_http._tcp.local", "_ipp._tcp.local"}, dnsmessage.TypePTR)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := ParseMDNS(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(msg.Questions) != 2 || msg.Questions[0].Name != "_http._tcp.local" || msg.Questions[1].Type != "PTR" {
		t.Fatalf("questions = %+v", msg.Questions)
	}
	// Walk both questions and confirm QCLASS has the QU bit and QTYPE stays PTR.
	off := 12
	for i := 0; i < 2; i++ {
		for off < len(raw) {
			l := int(raw[off])
			if l == 0 {
				off++
				break
			}
			if l&0xc0 == 0xc0 {
				off += 2
				break
			}
			off += 1 + l
		}
		qtype := binary.BigEndian.Uint16(raw[off : off+2])
		qclass := binary.BigEndian.Uint16(raw[off+2 : off+4])
		if qtype != uint16(dnsmessage.TypePTR) {
			t.Errorf("question %d qtype = %d", i, qtype)
		}
		if qclass&0x8000 == 0 || qclass&0x7fff != 1 {
			t.Errorf("question %d qclass = %#x, want QU|IN", i, qclass)
		}
		off += 4
	}
}

func TestMDNSSRVPInstanceInstances(t *testing.T) {
	m := NewMDNS(InterfaceInfo{})
	// SRV + A records announce several DNS-SD instances on one host.
	raw := buildTestMDNSResponse(t, []dnsmessage.Resource{
		srvRR(t, "Living Room._airplay._tcp.local", "Living-Room.local", 7000),
		srvRR(t, "macbook._companion-link._tcp.local", "Living-Room.local", 49152),
		srvRR(t, "pi._ssh._tcp.local", "Living-Room.local", 2222),
		aRR(t, "Living-Room.local", "192.168.1.95"),
	})
	msg, err := ParseMDNS(raw)
	if err != nil {
		t.Fatal(err)
	}
	sights := m.ingest(msg, "192.168.1.95", "mdns-query")
	if len(sights) == 0 {
		t.Fatal("expected a sighting")
	}
	var got []MDNSServiceInstance
	for _, s := range sights {
		if s.IP == "192.168.1.95" {
			got = s.MDNSServices
		}
	}
	has := func(svc string, port int, name string) bool {
		for _, it := range got {
			if it.Service == svc && it.Port == port && it.Name == name {
				return true
			}
		}
		return false
	}
	if !has("airplay", 7000, "living room") || !has("companion-link", 49152, "macbook") || !has("ssh", 2222, "pi") {
		t.Errorf("MDNSServices = %+v", got)
	}

	// PTR arriving after SRV+A also yields the instance.
	m2 := NewMDNS(InterfaceInfo{})
	rawA := buildTestMDNSResponse(t, []dnsmessage.Resource{
		srvRR(t, "Living Room._airplay._tcp.local", "Living-Room.local", 7000),
		aRR(t, "Living-Room.local", "192.168.1.96"),
	})
	msgA, _ := ParseMDNS(rawA)
	m2.ingest(msgA, "192.168.1.96", "mdns-passive")
	rawPTR := buildTestMDNSResponse(t, []dnsmessage.Resource{
		ptrRR(t, "_airplay._tcp.local", "Living Room._airplay._tcp.local"),
	})
	msgPTR, _ := ParseMDNS(rawPTR)
	sights2 := m2.ingest(msgPTR, "192.168.1.96", "mdns-passive")
	found := false
	for _, s := range sights2 {
		for _, it := range s.MDNSServices {
			if it.Service == "airplay" && it.Port == 7000 {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("PTR after SRV/A missing instance: %+v", sights2)
	}

	// MergeMDNSServices dedupes and caps at 32.
	var many []MDNSServiceInstance
	for i := 0; i < 40; i++ {
		many = append(many, MDNSServiceInstance{Service: "svc", Port: 1000 + i, Name: "x"})
	}
	many = append(many, MDNSServiceInstance{Service: "svc", Port: 1000, Name: "x"})
	merged := MergeMDNSServices(nil, many)
	if len(merged) != 32 {
		t.Errorf("merged len = %d, want 32", len(merged))
	}
	dup := MergeMDNSServices([]MDNSServiceInstance{{Service: "ssh", Port: 22, Name: "a"}}, []MDNSServiceInstance{{Service: "SSH", Port: 22, Name: "A"}})
	if len(dup) != 1 {
		t.Errorf("dedupe failed: %+v", dup)
	}
	if got := MergeMDNSServices(nil, nil); got != nil {
		t.Errorf("empty merge = %+v, want nil", got)
	}
}
