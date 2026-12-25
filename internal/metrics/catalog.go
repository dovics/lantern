package metrics

import (
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"

	"github.com/dovics/lantern/internal/scanner"
)

// ServiceItem is one entry of the derived service catalog (GET /api/services).
type ServiceItem struct {
	ID         string  `json:"id"`
	DeviceID   int64   `json:"device_id"`
	DeviceName string  `json:"device_name"`
	IP         string  `json:"ip"`
	Network    string  `json:"network"`
	Kind       string  `json:"kind"`
	Label      string  `json:"label"`
	URL        *string `json:"url"`
	Ports      []int   `json:"ports"`
	Protocol   string  `json:"protocol"`
	Source     string  `json:"source"`
	Confidence float64 `json:"confidence"`
	Reason     string  `json:"reason"`
}

// ServiceKind constants. The set is intentionally small and extensible.
const (
	KindHomeAssistant = "home-assistant"
	KindNAS           = "nas"
	KindPlex          = "plex"
	KindJellyfin      = "jellyfin"
	KindAirPlay       = "airplay"
	KindPrinter       = "printer"
	KindWeb           = "web"
	KindSSH           = "ssh"
	KindRDP           = "rdp"
	KindRouter        = "router"
	KindMedia         = "media"
	KindIoT           = "iot"
	KindOther         = "other"
)

// CatalogItem IDs are stable strings: "dev-<deviceID>-<kind>-<primary port>"
// (or "-0" when no specific port is associated, e.g. mDNS-only services).
func serviceID(deviceID int64, kind string, port int) string {
	return fmt.Sprintf("dev-%d-%s-%d", deviceID, kind, port)
}

// DeriveServices builds the service catalog from device records. It is pure
// (no I/O) so it can be unit-tested and reused. Items are sorted by device
// then kind then primary port, making the output stable.
func DeriveServices(devices []scanner.Device, gatewayIP string) []ServiceItem {
	var out []ServiceItem
	for _, d := range devices {
		out = append(out, deriveDevice(d, gatewayIP)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].DeviceID != out[j].DeviceID {
			return out[i].DeviceID < out[j].DeviceID
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		pi, pj := 0, 0
		if len(out[i].Ports) > 0 {
			pi = out[i].Ports[0]
		}
		if len(out[j].Ports) > 0 {
			pj = out[j].Ports[0]
		}
		if pi != pj {
			return pi < pj
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func deriveDevice(d scanner.Device, gatewayIP string) []ServiceItem {
	network := scanner.NormalizeNetwork(d.Network)
	isGW := d.IsGateway || (network == scanner.NetworkLAN && gatewayIP != "" && d.IP == gatewayIP)
	if d.IP == "" && len(d.Services) == 0 {
		return nil
	}
	ports := append([]int(nil), d.OpenPorts...)
	sort.Ints(ports)
	portSet := map[int]bool{}
	for _, p := range ports {
		portSet[p] = true
	}
	svcs := map[string]bool{}
	var svcList []string
	for _, s := range d.Services {
		s = strings.ToLower(strings.TrimSpace(s))
		if s != "" && !svcs[s] {
			svcs[s] = true
			svcList = append(svcList, s)
		}
	}
	hasSvc := func(names ...string) bool {
		for _, n := range names {
			if svcs[n] {
				return true
			}
		}
		return false
	}
	firstSvc := func(names ...string) string {
		for _, n := range names {
			if svcs[n] {
				return n
			}
		}
		return ""
	}
	base := func() ServiceItem {
		return ServiceItem{
			DeviceID: d.ID, DeviceName: d.DisplayName(), IP: d.IP, Network: network,
		}
	}
	var items []ServiceItem
	seenKind := map[string]bool{}
	add := func(it ServiceItem) {
		if seenKind[it.Kind] {
			// Merge extra ports into the existing item of the same kind.
			for i := range items {
				if items[i].Kind == it.Kind {
					items[i].Ports = mergePorts(items[i].Ports, it.Ports...)
					if items[i].URL == nil && it.URL != nil {
						items[i].URL = it.URL
					}
					if it.Confidence > items[i].Confidence {
						items[i].Confidence = it.Confidence
						items[i].Reason = it.Reason
					}
					return
				}
			}
			return
		}
		seenKind[it.Kind] = true
		items = append(items, it)
	}
	httpURL := func(port int, tls bool) *string {
		if d.IP == "" {
			return nil
		}
		scheme := "http"
		if tls {
			scheme = "https"
		}
		u := scheme + "://" + hostForURL(d.IP) + ":" + strconv.Itoa(port) + "/"
		return &u
	}

	// --- per-port http(s) web services ---
	webPorts := map[int]bool{80: false, 443: true, 8080: false, 8000: false, 8443: true, 8008: false, 8888: false, 5000: false, 5001: true}
	if d.HTTPPort > 0 {
		if _, known := webPorts[d.HTTPPort]; !known {
			webPorts[d.HTTPPort] = false
		}
	}
	isOpen := func(p int) bool { return portSet[p] || (d.HTTPPort == p && (d.HTTPTitle != "" || d.HTTPServer != "")) }

	modelText := strings.ToLower(d.Model + " " + d.Hostname + " " + d.Vendor)
	// Known app services by port first (higher specificity than generic web).
	if isOpen(8123) || hasSvc("home-assistant", "homeassistant", "hass") || strings.Contains(modelText, "home assistant") || strings.Contains(strings.ToLower(d.HTTPTitle), "home assistant") {
		it := newItem(base(), d, KindHomeAssistant, "Home Assistant", "http", "port",
			[]int{8123}, httpURL(8123, false), 0.95,
			"8123 端口或 Home Assistant 特征", portSet[8123])
		add(it)
	}
	if isOpen(32400) || hasSvc("plex", "plexmediaserver") || strings.Contains(modelText, "plex") {
		it := newItem(base(), d, KindPlex, "Plex", "http", "port",
			portsPresent(portSet, 32400), httpURL(32400, false), 0.95,
			"32400 端口或 Plex 特征", portSet[32400])
		add(it)
	}
	if isOpen(8096) || hasSvc("jellyfin") || strings.Contains(modelText, "jellyfin") {
		it := newItem(base(), d, KindJellyfin, "Jellyfin", "http", "port",
			portsPresent(portSet, 8096), httpURL(8096, false), 0.95,
			"8096 端口或 Jellyfin 特征", portSet[8096])
		add(it)
	}
	// --- NAS: vendor keywords, NAS-only ports, file sharing services ---
	nasPorts := portsPresent(portSet, 5000, 5001, 445, 548)
	nasFileSvc := firstSvc("smb", "cifs", "afp", "timemachine", "nfs", "dsm", "qnap")
	nasVendor := strings.Contains(modelText, "synology") || strings.Contains(modelText, "diskstation") ||
		strings.Contains(modelText, "qnap") || strings.Contains(modelText, "truenas") || strings.Contains(modelText, "freenas") ||
		strings.Contains(modelText, "unraid") || d.Type == scanner.TypeNAS
	if len(nasPorts) > 0 || nasFileSvc != "" || nasVendor {
		label := "NAS 文件服务"
		if nasVendor && (strings.Contains(modelText, "synology") || strings.Contains(modelText, "diskstation")) {
			label = "Synology DSM"
		}
		proto := "smb"
		var u *string
		// Prefer a web URL when a management HTTP port is open.
		switch {
		case isOpen(5001):
			u = httpURL(5001, true)
			proto = "https"
		case isOpen(5000):
			u = httpURL(5000, false)
			proto = "http"
		default:
			if d.IP != "" {
				sv := "smb://" + hostForURL(d.IP) + "/"
				u = &sv
			}
		}
		reason := "NAS 端口/服务或厂商特征"
		conf := 0.85
		if nasFileSvc != "" {
			reason = "文件共享服务（" + nasFileSvc + "）"
			conf = 0.9
		} else if nasVendor {
			reason = "NAS 厂商或手动类型"
			conf = 0.85
		}
		it := newItem(base(), d, KindNAS, label, proto,
			pickSource(len(nasPorts) > 0, nasFileSvc != "", nasVendor),
			nasPorts, u, conf, reason, len(nasPorts) > 0)
		add(it)
	}
	// --- printers ---
	printerPorts := portsPresent(portSet, 631, 9100, 515)
	if len(printerPorts) > 0 || hasSvc("ipp", "ipps", "printer", "printer-service", "lpd", "pdl-datastream") || d.Type == scanner.TypePrinter {
		proto := "ipp"
		var u *string
		if isOpen(631) {
			u = httpURL(631, false)
			proto = "http"
		} else if d.IP != "" {
			sv := "ipp://" + hostForURL(d.IP) + ":631/printers"
			u = &sv
		}
		it := newItem(base(), d, KindPrinter, "打印机", proto,
			pickSource(len(printerPorts) > 0, hasSvc("ipp", "ipps", "printer", "printer-service", "lpd", "pdl-datastream"), d.Type == scanner.TypePrinter),
			printerPorts, u, 0.9, "打印端口/服务或打印机类型", len(printerPorts) > 0)
		add(it)
	}
	// --- airplay (mDNS) ---
	if hasSvc("airplay", "raop") {
		it := newItem(base(), d, KindAirPlay, "AirPlay 投屏/音频", "airplay", "mdns",
			portsPresent(portSet, 7000, 5000, 49152), nil, 0.9,
			"mDNS "+firstSvc("airplay", "raop")+" 服务", false)
		add(it)
	}
	// --- router / IGD ---
	if isGW || hasSvc("igd", "wan-ip-connection", "layer3-forwarding", "network-sync-service") || d.Type == scanner.TypeRouter {
		proto := "http"
		var u *string
		var ports []int
		if d.IP != "" && (portSet[80] || portSet[443] || d.HTTPPort == 80 || d.HTTPPort == 443) {
			if portSet[443] && !portSet[80] {
				u = httpURL(443, true)
				proto = "https"
				ports = []int{443}
			} else {
				u = httpURL(80, false)
				ports = mergePorts([]int{80}, portsPresent(portSet, 443)...)
			}
		} else if d.IP != "" {
			sv := "http://" + hostForURL(d.IP) + "/"
			u = &sv
		}
		ports = mergePorts(ports, portsPresent(portSet, 80, 443)...)
		reason := "UPnP IGD/网络同步服务或路由器类型"
		if isGW {
			reason = "默认网关设备"
		}
		it := newItem(base(), d, KindRouter, "路由器管理", proto,
			pickSource(isGW, hasSvc("igd", "wan-ip-connection", "layer3-forwarding"), d.Type == scanner.TypeRouter),
			ports, u, 1.0, reason, isGW || len(ports) > 0)
		add(it)
	}
	// --- media (DLNA/SSDP media) ---
	if hasSvc("media", "dlna", "mediaserver", "contentdirectory", "connectionmanager", "avtransport", "renderingcontrol") {
		it := newItem(base(), d, KindMedia, "DLNA/媒体服务", "upnp", "ssdp",
			nil, nil, 0.8, "SSDP/DLNA 媒体服务", false)
		add(it)
	}
	// --- ssh ---
	if isOpen(22) || hasSvc("ssh", "sftp-ssh") {
		var u *string
		if d.IP != "" {
			sv := "ssh://" + hostForURL(d.IP) + ":22/"
			u = &sv
		}
		it := newItem(base(), d, KindSSH, "SSH 远程登录", "ssh",
			pickSource(portSet[22], hasSvc("ssh", "sftp-ssh"), false),
			[]int{22}, u, 0.9, "22 端口或 ssh 服务标签", portSet[22])
		add(it)
	}
	// --- rdp ---
	if isOpen(3389) || hasSvc("rdp", "ms-wbt-server") {
		var u *string
		if d.IP != "" {
			sv := "rdp://" + hostForURL(d.IP) + ":3389"
			u = &sv
		}
		it := newItem(base(), d, KindRDP, "远程桌面 (RDP)", "rdp",
			pickSource(portSet[3389], hasSvc("rdp", "ms-wbt-server"), false),
			[]int{3389}, u, 0.9, "3389 端口或 rdp 服务标签", portSet[3389])
		add(it)
	}
	// --- web: remaining open http(s) ports, HTTP title/server, or web labels ---
	var webPortsOpen []int
	for p, tls := range webPorts {
		if p == 8123 || p == 32400 || p == 8096 {
			continue // already covered by the specific apps above
		}
		// NAS management ports are represented by the NAS item (which already
		// points its URL at the DSM/QTS UI).
		if (p == 5000 || p == 5001) && seenKind[KindNAS] {
			continue
		}
		if isOpen(p) {
			webPortsOpen = append(webPortsOpen, p)
			_ = tls
		} else if p == 80 && (d.HTTPTitle != "" || d.HTTPServer != "") && d.HTTPPort == 0 {
			webPortsOpen = append(webPortsOpen, 80)
		}
	}
	sort.Ints(webPortsOpen)
	webSvc := hasSvc("web", "http", "https", "www", "nginx", "apache", "caddy", "traefik")
	if len(webPortsOpen) > 0 || webSvc || d.HTTPTitle != "" || d.HTTPServer != "" {
		label := "Web 服务"
		if d.HTTPTitle != "" {
			label = d.HTTPTitle
		} else if d.HTTPServer != "" {
			label = d.HTTPServer
		}
		// URL: prefer the first non-TLS port, else HTTPS, else the HTTP hint port.
		primary := 0
		for _, p := range webPortsOpen {
			if !webPorts[p] {
				primary = p
				break
			}
		}
		if primary == 0 && len(webPortsOpen) > 0 {
			primary = webPortsOpen[0]
		}
		if primary == 0 && d.HTTPPort > 0 {
			primary = d.HTTPPort
		}
		var u *string
		if primary > 0 {
			u = httpURL(primary, webPorts[primary])
		}
		source := "port"
		reason := "开放 Web 端口"
		if d.HTTPTitle != "" && d.HTTPServer != "" {
			reason = "HTTP 标题「" + d.HTTPTitle + "」/ Server " + d.HTTPServer
		} else if d.HTTPTitle != "" {
			reason = "HTTP 标题「" + d.HTTPTitle + "」"
		} else if d.HTTPServer != "" {
			reason = "HTTP Server " + d.HTTPServer
		} else if webSvc {
			source = "service"
			reason = "mDNS/SSDP web 标签"
		}
		it := newItem(base(), d, KindWeb, label, "http", source,
			webPortsOpen, u, 0.8, reason, len(webPortsOpen) > 0)
		add(it)
	}
	// --- iot ---
	iotSvc := firstSvc("homekit", "hap", "hue", "mqtt", "googlecast", "spotify-connect", "companion-link", "asquic", "androidtvremote2", "sleep-proxy", "tailremote")
	if iotSvc != "" || isOpen(1883) || isOpen(8883) || isOpen(8008) || isOpen(8009) {
		label := "智能/物联网设备"
		if iotSvc != "" {
			label = "IoT (" + iotSvc + ")"
		}
		it := newItem(base(), d, KindIoT, label, "mdns", "mdns",
			portsPresent(portSet, 1883, 8883, 8008, 8009), nil, 0.7,
			"mDNS/IoT 服务标签或端口", len(portsPresent(portSet, 1883, 8883, 8008, 8009)) > 0)
		add(it)
	}
	// --- known open ports not covered above ---
	covered := map[int]bool{22: true, 3389: true, 631: true, 9100: true, 515: true, 1883: true, 8883: true, 8008: true, 8009: true, 548: true, 445: true}
	for _, p := range ports {
		if covered[p] {
			continue
		}
		if _, isWeb := webPorts[p]; isWeb {
			continue
		}
		if p == 5000 || p == 5001 || p == 32400 || p == 8096 || p == 8123 {
			continue
		}
		var u *string
		if d.IP != "" {
			sv := "tcp://" + hostForURL(d.IP) + ":" + strconv.Itoa(p)
			u = &sv
		}
		it := newItem(base(), d, KindOther, fmt.Sprintf("TCP %d", p), "tcp", "port",
			[]int{p}, u, 0.4, "检测到开放端口 "+strconv.Itoa(p), true)
		add(it)
	}

	for i := range items {
		if items[i].Ports == nil {
			items[i].Ports = []int{}
		}
	}
	return items
}

// newItem builds a complete ServiceItem with a stable ID and non-nil ports.
func newItem(b ServiceItem, d scanner.Device, kind, label, protocol, source string, ports []int, url *string, conf float64, reason string, portMatched bool) ServiceItem {
	if len(ports) == 0 {
		ports = []int{}
	}
	_ = portMatched
	b.Kind = kind
	b.Label = label
	b.Protocol = protocol
	b.Source = source
	b.Ports = ports
	b.URL = url
	b.Confidence = conf
	b.Reason = reason
	b.ID = serviceID(d.ID, kind, firstPort(ports))
	return b
}

func hostForURL(ip string) string {
	if strings.Contains(ip, ":") && !strings.HasPrefix(ip, "[") {
		return "[" + ip + "]"
	}
	// Resolve hostnames per-request is undesirable; raw values pass through.
	if net.ParseIP(ip) == nil {
		return ip
	}
	return ip
}

func portsPresent(set map[int]bool, ps ...int) []int {
	out := []int{}
	for _, p := range ps {
		if set[p] {
			out = append(out, p)
		}
	}
	return out
}

func mergePorts(existing []int, more ...int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(existing)+len(more))
	for _, p := range existing {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range more {
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out
}

func firstPort(ports []int) int {
	if len(ports) == 0 {
		return 0
	}
	return ports[0]
}

// pickSource picks "port" / "service" / "device" based on which signals hit.
func pickSource(port, service, device bool) string {
	switch {
	case port:
		return "port"
	case service:
		return "service"
	default:
		return "device"
	}
}
