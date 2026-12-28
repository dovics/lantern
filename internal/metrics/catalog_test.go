package metrics

import (
	"strings"
	"testing"

	"github.com/dovics/lantern/internal/scanner"
)

func TestDeriveServicesKindsAndStability(t *testing.T) {
	devices := []scanner.Device{
		{ID: 7, IP: "192.168.1.1", Hostname: "Huawei IGD", Type: scanner.TypeRouter, IsGateway: true,
			OpenPorts: []int{80, 443}, Services: []string{"igd", "wan-ip-connection"}, Network: "lan"},
		{ID: 4, IP: "192.168.1.18", Name: "Windows Desktop", Hostname: "win-desktop", Type: scanner.TypeComputer,
			OpenPorts: []int{22, 80, 3389}, HTTPTitle: "401 Unauthorized", HTTPPort: 80,
			Services: []string{"win-desktop"}, Network: "lan"},
		{ID: 5, IP: "192.168.1.34", Type: scanner.TypeNAS, Hostname: "synology", Model: "DS920+",
			OpenPorts: []int{5000, 5001, 445, 8096}, Services: []string{"smb"}, Network: "lan"},
		{ID: 6, IP: "192.168.1.35", Hostname: "printer", Type: scanner.TypePrinter, OpenPorts: []int{631, 9100}, Network: "lan"},
		{ID: 8, IP: "192.168.1.41", Hostname: "living-room", Type: scanner.TypeIoT,
			Services: []string{"airplay", "raop"}, OpenPorts: []int{7000}, Network: "lan"},
		{ID: 9, IP: "192.168.1.45", Hostname: "hass", Type: scanner.TypeUnknown, OpenPorts: []int{8123}, Network: "lan"},
		{ID: 10, IP: "192.168.1.46", Hostname: "plexbox", OpenPorts: []int{32400}, Network: "lan"},
		{ID: 11, IP: "192.168.1.47", Hostname: "jelly", OpenPorts: []int{8096}, Network: "lan"},
		{ID: 12, IP: "192.168.1.49", Hostname: "tv", Services: []string{"mediaserver", "dial"}, Network: "lan"},
		{ID: 13, IP: "192.168.1.53", Hostname: "sensor", Services: []string{"mqtt", "homekit"}, Network: "lan"},
		{ID: 14, IP: "100.64.0.5", Hostname: "laptop", Network: "tailnet", Services: []string{"tailscale"}},
	}
	got := DeriveServices(devices, "192.168.1.1")
	byDevKind := map[string]ServiceItem{}
	for _, it := range got {
		if _, dup := byDevKind[it.ID]; dup {
			t.Errorf("duplicate service id %q", it.ID)
		}
		if it.ID == "" || it.DeviceName == "" {
			t.Errorf("incomplete item: %+v", it)
		}
		if it.Ports == nil {
			t.Errorf("nil ports on %s", it.ID)
		}
		byDevKind[it.ID] = it
	}
	find := func(deviceID int64, kind string) *ServiceItem {
		for i := range got {
			if got[i].DeviceID == deviceID && got[i].Kind == kind {
				return &got[i]
			}
		}
		return nil
	}
	checks := []struct {
		dev  int64
		kind string
		url  string
	}{
		{7, KindRouter, "http://192.168.1.1:80/"},
		{4, KindSSH, "ssh://192.168.1.18:22/"},
		{4, KindRDP, "rdp://192.168.1.18:3389"},
		{4, KindWeb, "http://192.168.1.18:80/"},
		{5, KindNAS, "https://192.168.1.34:5001/"},
		{5, KindJellyfin, "http://192.168.1.34:8096/"},
		{6, KindPrinter, "http://192.168.1.35:631/"},
		{8, KindAirPlay, ""},
		{9, KindHomeAssistant, "http://192.168.1.45:8123/"},
		{10, KindPlex, "http://192.168.1.46:32400/"},
		{11, KindJellyfin, "http://192.168.1.47:8096/"},
		{12, KindMedia, ""},
		{13, KindIoT, ""},
	}
	for _, c := range checks {
		it := find(c.dev, c.kind)
		if it == nil {
			t.Errorf("device %d: missing kind %s", c.dev, c.kind)
			continue
		}
		gotURL := ""
		if it.URL != nil {
			gotURL = *it.URL
		}
		if gotURL != c.url {
			t.Errorf("device %d %s url = %q, want %q", c.dev, c.kind, gotURL, c.url)
		}
		if it.Confidence <= 0 || it.Reason == "" || it.Label == "" {
			t.Errorf("device %d %s incomplete metadata: %+v", c.dev, c.kind, *it)
		}
	}
	// The Windows desktop must not produce NAS/plex noise; the NAS must not
	// produce web (5000 is consumed by NAS) or ssh.
	if it := find(5, KindWeb); it != nil {
		t.Errorf("nas device should not also produce web: %+v", *it)
	}
	// DisplayName is used for device_name; tailnet devices derive their own
	// items only from their data (tailscale label => iot? no: only known labels).
	for _, it := range got {
		if it.DeviceID == 14 && it.Kind != KindIoT {
			t.Errorf("tailnet device 14 unexpected kind %s", it.Kind)
		}
	}
	// Output ordering: by device id, then kind, then first port.
	for i := 1; i < len(got); i++ {
		a, b := got[i-1], got[i]
		if a.DeviceID > b.DeviceID {
			t.Fatalf("not sorted by device: %d before %d", a.DeviceID, b.DeviceID)
		}
		if a.DeviceID == b.DeviceID && a.Kind > b.Kind {
			t.Fatalf("not sorted by kind on device %d: %s before %s", a.DeviceID, a.Kind, b.Kind)
		}
	}
	// Deterministic across runs.
	again := DeriveServices(devices, "192.168.1.1")
	if len(again) != len(got) {
		t.Fatalf("derivation not deterministic: %d vs %d", len(again), len(got))
	}
	for i := range got {
		if got[i].ID != again[i].ID || got[i].Kind != again[i].Kind {
			t.Errorf("unstable order at %d: %s vs %s", i, got[i].ID, again[i].ID)
		}
	}
}

func TestDeriveServicesWebTitleAndUnknownPort(t *testing.T) {
	devs := []scanner.Device{
		{ID: 1, IP: "10.0.0.5", Hostname: "nas", OpenPorts: []int{8080, 9999}, HTTPServer: "nginx", HTTPTitle: "My Panel", HTTPPort: 8080, Network: "lan"},
	}
	got := DeriveServices(devs, "")
	var web, other *ServiceItem
	for i := range got {
		switch got[i].Kind {
		case KindWeb:
			web = &got[i]
		case KindOther:
			other = &got[i]
		}
	}
	if web == nil || web.Label != "My Panel" || web.URL == nil || *web.URL != "http://10.0.0.5:8080/" {
		t.Fatalf("web item = %+v", web)
	}
	if other == nil || len(other.Ports) != 1 || other.Ports[0] != 9999 {
		t.Fatalf("other item = %+v", other)
	}
}

func TestSelectInitialTargets(t *testing.T) {
	devices := []scanner.Device{
		{ID: 1, IP: "192.168.1.1", Type: scanner.TypeRouter, IsGateway: true, Online: true, LastSeen: 100},
		{ID: 2, IP: "192.168.1.16", Type: scanner.TypePhone, Online: true, LastSeen: 200},
		{ID: 3, IP: "192.168.1.17", Type: scanner.TypeComputer, Online: true, LastSeen: 50},
		{ID: 4, IP: "192.168.1.18", Type: scanner.TypeNAS, Online: true, LastSeen: 10},
		{ID: 5, IP: "192.168.1.34", Type: scanner.TypeUnknown, Online: true, LastSeen: 300},
		{ID: 6, IP: "192.168.1.35", Type: scanner.TypePrinter, Online: true, LastSeen: 300},
		{ID: 7, IP: "192.168.1.36", Type: scanner.TypeComputer, Online: false, LastSeen: 999},
		{ID: 8, IP: "192.168.1.41", Type: scanner.TypeIoT, Online: true, LastSeen: 999},
		{ID: 9, IP: "192.168.1.45", Type: scanner.TypeRouter, Online: true, LastSeen: 400},
		{ID: 10, IP: "192.168.1.46", Type: scanner.TypeComputer, Online: true, LastSeen: 120},
		{ID: 11, IP: "100.64.0.1", Type: scanner.TypeComputer, Online: true, LastSeen: 999, Network: "tailnet"},
	}
	ids := selectInitialTargets(devices, "192.168.1.1", 8)
	if len(ids) == 0 || ids[0] != 1 {
		t.Fatalf("gateway must be first: %v", ids)
	}
	// Gateway + up to 5 non-phone/iot online LAN devices, priority first.
	if len(ids) != 6 {
		t.Fatalf("initial targets = %v, want gateway + 5 = 6", ids)
	}
	for _, id := range ids {
		if id == 2 || id == 8 || id == 11 || id == 7 {
			t.Errorf("excluded device %d selected: %v", id, ids)
		}
	}
	// Respect smaller max.
	ids = selectInitialTargets(devices, "192.168.1.1", 3)
	if len(ids) != 3 || ids[0] != 1 {
		t.Fatalf("max=3 targets = %v", ids)
	}
	// Gateway discovered without the is_gateway flag still matches by IP.
	noFlag := []scanner.Device{{ID: 20, IP: "192.168.1.1", Type: scanner.TypeRouter, Online: true}}
	if ids := selectInitialTargets(noFlag, "192.168.1.1", 8); len(ids) != 1 || ids[0] != 20 {
		t.Fatalf("gateway by IP: %v", ids)
	}
}

func TestDeriveServicesExtendedKinds(t *testing.T) {
	devices := []scanner.Device{
		// VNC by port and by mDNS rfb instance (non-default SRV port 5905).
		{ID: 1, IP: "192.168.1.65", Hostname: "vncbox", OpenPorts: []int{5985}, Network: "lan", MDNSServices: []scanner.MDNSServiceInstance{{Service: "rfb", Port: 5905, Name: "vncbox"}}},
		// Windows host with SMB only: smb kind, no NAS item.
		{ID: 2, IP: "192.168.1.66", Hostname: "win", OpenPorts: []int{139, 445, 3389}, Network: "lan"},
		// Synology NAS: both nas (device-level) and smb (file sharing) items.
		{ID: 3, IP: "192.168.1.67", Hostname: "synology", Type: scanner.TypeNAS, OpenPorts: []int{5000, 5001, 445}, Network: "lan"},
		// RTSP camera via 554 and ONVIF mDNS instance.
		{ID: 4, IP: "192.168.1.68", Hostname: "cam", OpenPorts: []int{554, 8554}, Network: "lan", MDNSServices: []scanner.MDNSServiceInstance{{Service: "onvif", Port: 8080}}},
		// Ollama on 11434.
		{ID: 5, IP: "192.168.1.69", Hostname: "gpu", OpenPorts: []int{11434}, Network: "lan"},
		// Ollama by HTTP header only.
		{ID: 6, IP: "192.168.1.72", Hostname: "llm", OpenPorts: []int{8080}, HTTPTitle: "Ollama", HTTPPort: 8080, Network: "lan"},
		// Apple companion-link/asquic mDNS: apple item, NOT iot.
		{ID: 7, IP: "192.168.1.73", Hostname: "ipad", Services: []string{"companion-link", "asquic"}, MDNSServices: []scanner.MDNSServiceInstance{{Service: "companion-link", Port: 49152, Name: "ipad"}, {Service: "asquic", Port: 443, Name: "ipad"}}, Network: "lan"},
		// HomeKit stays iot, separate from apple.
		{ID: 8, IP: "192.168.1.74", Hostname: "homebridge", Services: []string{"homekit", "hap"}, Network: "lan"},
		// mDNS instances with SRV ports without open_ports: ssh, smb, http, ipp.
		{ID: 9, IP: "192.168.1.75", Hostname: "pi", Network: "lan", MDNSServices: []scanner.MDNSServiceInstance{
			{Service: "ssh", Port: 2222, Name: "pi"}, {Service: "http", Port: 80, Name: "pi"},
			{Service: "smb", Port: 445, Name: "pi"}, {Service: "ipp", Port: 631, Name: "pi"},
			{Service: "googlecast", Port: 8009, Name: "pi"},
		}},
		// Unrecognized mDNS service only: no catalog item noise.
		{ID: 10, IP: "192.168.1.78", Hostname: "mystery", MDNSServices: []scanner.MDNSServiceInstance{{Service: "weird-svc", Port: 1234, Name: "x"}}, Network: "lan"},
	}
	got := DeriveServices(devices, "")
	find := func(dev int64, kind string) *ServiceItem {
		for i := range got {
			if got[i].DeviceID == dev && got[i].Kind == kind {
				return &got[i]
			}
		}
		return nil
	}
	urlOf := func(it *ServiceItem) string {
		if it == nil || it.URL == nil {
			return ""
		}
		return *it.URL
	}
	must := func(dev int64, kind, wantURL string, wantPorts ...int) *ServiceItem {
		t.Helper()
		it := find(dev, kind)
		if it == nil {
			t.Errorf("device %d: missing kind %s", dev, kind)
			return nil
		}
		if gotURL := urlOf(it); gotURL != wantURL {
			t.Errorf("device %d %s url = %q, want %q", dev, kind, gotURL, wantURL)
		}
		if len(wantPorts) > 0 {
			if len(it.Ports) != len(wantPorts) {
				t.Errorf("device %d %s ports = %v, want %v", dev, kind, it.Ports, wantPorts)
			} else {
				for i := range wantPorts {
					if it.Ports[i] != wantPorts[i] {
						t.Errorf("device %d %s ports = %v, want %v", dev, kind, it.Ports, wantPorts)
						break
					}
				}
			}
		}
		if it.Label == "" || it.Reason == "" || it.Protocol == "" || it.Confidence <= 0 {
			t.Errorf("device %d %s incomplete metadata: %+v", dev, kind, *it)
		}
		return it
	}

	// 1: VNC from mDNS rfb SRV port.
	vnc := must(1, KindVNC, "vnc://192.168.1.65:5905", 5905)
	if vnc != nil && (vnc.Label != "VNC 远程桌面" || vnc.Protocol != "vnc") {
		t.Errorf("vnc meta = %+v", *vnc)
	}
	// 2: plain Windows SMB host -> smb, no nas.
	smb2 := must(2, KindSMB, "smb://192.168.1.66/", 139, 445)
	if smb2 != nil && (smb2.Label != "SMB/文件共享" || smb2.Protocol != "smb") {
		t.Errorf("smb meta = %+v", *smb2)
	}
	if find(2, KindNAS) != nil {
		t.Errorf("plain SMB host should not be NAS: %+v", *find(2, KindNAS))
	}
	// 3: Synology keeps both nas and smb.
	must(3, KindNAS, "https://192.168.1.67:5001/", 445, 5000, 5001)
	must(3, KindSMB, "smb://192.168.1.67/", 445)
	// 4: camera with 554 (primary URL) and 8554 merged, mdns onvif port merged too.
	cam := must(4, KindCamera, "rtsp://192.168.1.68:554/", 554, 8080, 8554)
	if cam != nil && (cam.Label != "摄像头/RTSP 视频流" || cam.Protocol != "rtsp") {
		t.Errorf("camera meta = %+v", *cam)
	}
	// 5 & 6: Ollama by port / by HTTP header.
	oll := must(5, KindOllama, "http://192.168.1.69:11434/", 11434)
	if oll != nil && oll.Label != "Ollama (本地大模型)" {
		t.Errorf("ollama meta = %+v", *oll)
	}
	must(6, KindOllama, "http://192.168.1.72:11434/")
	// 7: Apple services -> apple kind, not iot.
	apple := must(7, KindApple, "")
	if apple != nil {
		if apple.Protocol != "mdns" || !strings.Contains(apple.Label, "companion-link") {
			t.Errorf("apple meta = %+v", *apple)
		}
		if len(apple.Ports) == 0 || apple.Ports[0] != 443 && apple.Ports[0] != 49152 {
			t.Errorf("apple ports = %v", apple.Ports)
		}
	}
	if find(7, KindIoT) != nil {
		t.Errorf("Apple device should not produce iot item: %+v", *find(7, KindIoT))
	}
	// 8: HomeKit stays iot.
	must(8, KindIoT, "")
	// 9: mDNS instance ports surface without open_ports.
	ssh := must(9, KindSSH, "ssh://192.168.1.75:2222/", 2222)
	if ssh != nil && ssh.Source != "service" {
		t.Errorf("ssh source = %q", ssh.Source)
	}
	must(9, KindSMB, "smb://192.168.1.75/", 445)
	web := must(9, KindWeb, "http://192.168.1.75:80/", 80)
	if web != nil && web.Source != "service" {
		t.Errorf("web source = %q", web.Source)
	}
	must(9, KindPrinter, "http://192.168.1.75:631/", 631)
	must(9, KindIoT, "")
	// 10: unknown mDNS service does not create catalog noise.
	if items := deriveDevice(devices[9], ""); len(items) != 0 {
		t.Errorf("mystery device items = %+v, want none", items)
	}
	// covered ports no longer leak into "other".
	for _, p := range []int{554, 8554, 5900, 5901, 11434, 139, 88} {
		d := scanner.Device{ID: 50, IP: "10.0.0.50", OpenPorts: []int{p}, Network: "lan"}
		for _, it := range deriveDevice(d, "") {
			if it.Kind == KindOther {
				t.Errorf("port %d leaked into other: %+v", p, it)
			}
		}
	}
	// 11434 is covered by ollama, not web/other.
	for _, it := range deriveDevice(scanner.Device{ID: 51, IP: "10.0.0.51", OpenPorts: []int{11434}, Network: "lan"}, "") {
		if it.Kind == KindWeb || it.Kind == KindOther {
			t.Errorf("11434 produced %s: %+v", it.Kind, it)
		}
	}
}
