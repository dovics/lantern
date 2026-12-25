package metrics

import (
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
