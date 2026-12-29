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

	// Extended kinds (service catalog enhancement, migration 0013).
	KindVNC    = "vnc"
	KindSMB    = "smb"
	KindCamera = "camera"
	KindOllama = "ollama"
	KindApple  = "apple"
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
	// mDNS service instances (SRV service label + port + instance name).
	mdnsSvcPorts := map[string][]int{}
	mdnsPortOpen := map[int]bool{}
	for _, inst := range d.MDNSServices {
		label := strings.ToLower(strings.TrimSpace(inst.Service))
		if label == "" {
			continue
		}
		if inst.Port > 0 && inst.Port <= 65535 {
			mdnsSvcPorts[label] = append(mdnsSvcPorts[label], inst.Port)
			mdnsPortOpen[inst.Port] = true
		} else if _, ok := mdnsSvcPorts[label]; !ok {
			mdnsSvcPorts[label] = []int{}
		}
	}
	mdnsPortsFor := func(names ...string) []int {
		var out []int
		for _, n := range names {
			out = mergePorts(out, mdnsSvcPorts[n]...)
		}
		return out
	}
	hasMDNS := func(names ...string) bool {
		for _, n := range names {
			if _, ok := mdnsSvcPorts[n]; ok {
				return true
			}
		}
		return false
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
	// svcOrMDNS reports whether any name is present as an mDNS/SSDP service
	// label (d.Services) or as an mDNS SRV instance (d.MDNSServices).
	svcOrMDNS := func(names ...string) bool {
		return hasSvc(names...) || hasMDNS(names...)
	}
	firstSvcOrMDNS := func(names ...string) string {
		if n := firstSvc(names...); n != "" {
			return n
		}
		for _, n := range names {
			if _, ok := mdnsSvcPorts[n]; ok {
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
	webSvcSignalMDNS := false
	webPorts := map[int]bool{
		80: false, 443: true, 8080: false, 8000: false, 8443: true, 8008: false,
		8888: false, 5000: false, 5001: true,
		// Common plain-HTTP admin/dev dashboards added with the extended
		// fingerprint ports.
		3000: false, 3001: false, 8006: true, 8081: false, 8088: false, 8090: false,
		8880: false, 9000: false, 9001: false, 9090: false, 9091: false, 9443: true,
		10000: false, 18080: false, 30000: false,
	}
	if d.HTTPPort > 0 {
		if _, known := webPorts[d.HTTPPort]; !known {
			webPorts[d.HTTPPort] = false
		}
	}
	// mDNS http/https instances contribute web ports even when not in open_ports.
	for _, p := range mdnsPortsFor("http", "web", "www") {
		if _, known := webPorts[p]; !known {
			webPorts[p] = false
		}
	}
	for _, p := range mdnsPortsFor("https") {
		webPorts[p] = true
	}
	if hasMDNS("http", "web", "www") {
		// Instance without a port: still counts as a web service signal.
		webSvcSignalMDNS = true
	}
	isOpen := func(p int) bool {
		return portSet[p] || mdnsPortOpen[p] || (d.HTTPPort == p && (d.HTTPTitle != "" || d.HTTPServer != ""))
	}

	if hasMDNS("https") {
		webSvcSignalMDNS = true
	}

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
	// --- VNC remote desktop ---
	vncPorts := mergePorts(portsPresent(portSet, 5900, 5901), mdnsPortsFor("vnc", "rfb")...)
	vncSvc := svcOrMDNS("vnc", "rfb")
	if len(vncPorts) > 0 || vncSvc {
		primary := 5900
		if len(vncPorts) > 0 {
			primary = vncPorts[0]
		}
		var u *string
		if d.IP != "" {
			sv := "vnc://" + hostForURL(d.IP) + ":" + strconv.Itoa(primary)
			u = &sv
		}
		reason := "VNC 端口或服务"
		if vncSvc && len(vncPorts) == 0 {
			reason = "mDNS/SSDP " + firstSvcOrMDNS("vnc", "rfb") + " 服务"
		}
		it := newItem(base(), d, KindVNC, "VNC 远程桌面", "vnc",
			pickSource(len(vncPorts) > 0, vncSvc, false),
			vncPorts, u, 0.9, reason, len(vncPorts) > 0)
		add(it)
	}
	// --- SMB / file sharing (independent from the device-level nas item) ---
	smbPorts := mergePorts(portsPresent(portSet, 445, 139), mdnsPortsFor("smb", "cifs", "afp", "timemachine", "nfs", "afpovertcp")...)
	smbSvc := svcOrMDNS("smb", "cifs", "afp", "timemachine", "nfs", "afpovertcp")
	if len(smbPorts) > 0 || smbSvc {
		var u *string
		if d.IP != "" {
			sv := "smb://" + hostForURL(d.IP) + "/"
			u = &sv
		}
		reason := "SMB/文件共享端口或服务"
		if smbSvc {
			reason = "文件共享服务（" + firstSvcOrMDNS("smb", "cifs", "afp", "timemachine", "nfs", "afpovertcp") + "）"
		}
		it := newItem(base(), d, KindSMB, "SMB/文件共享", "smb",
			pickSource(len(smbPorts) > 0, smbSvc, false),
			smbPorts, u, 0.85, reason, len(smbPorts) > 0)
		add(it)
	}
	// --- Network cameras (RTSP) ---
	camPorts := mergePorts(portsPresent(portSet, 554, 8554), mdnsPortsFor("rtsp", "onvif")...)
	camSvc := svcOrMDNS("rtsp", "onvif", "_rtsp")
	if len(camPorts) > 0 || camSvc {
		primary := 554
		if len(camPorts) > 0 {
			primary = camPorts[0]
		}
		var u *string
		if d.IP != "" {
			sv := "rtsp://" + hostForURL(d.IP) + ":" + strconv.Itoa(primary) + "/"
			u = &sv
		}
		reason := "RTSP 摄像头端口或服务"
		if camSvc {
			reason = "摄像头/RTSP 服务（" + firstSvcOrMDNS("rtsp", "onvif", "_rtsp") + "）"
		}
		it := newItem(base(), d, KindCamera, "摄像头/RTSP 视频流", "rtsp",
			pickSource(len(camPorts) > 0, camSvc, false),
			camPorts, u, 0.85, reason, len(camPorts) > 0)
		add(it)
	}
	// --- Ollama (local LLM server) ---
	httpBlob := strings.ToLower(d.HTTPTitle + " " + d.HTTPServer)
	ollamaHit := isOpen(11434) || hasSvc("ollama") || strings.Contains(httpBlob, "ollama") || strings.Contains(modelText, "ollama")
	if ollamaHit {
		ollamaPorts := portsPresent(portSet, 11434)
		if len(ollamaPorts) == 0 {
			ollamaPorts = []int{11434}
		}
		reason := "11434 端口或 Ollama 特征"
		source := "port"
		if !portSet[11434] && !isOpen(11434) {
			source = "service"
			reason = "HTTP 标题/Server 含 Ollama"
		}
		it := newItem(base(), d, KindOllama, "Ollama (本地大模型)", "http", source,
			ollamaPorts, httpURL(11434, false), 0.9, reason, portSet[11434])
		add(it)
	}

	// --- NAS: vendor keywords, NAS-only ports, file sharing services ---
	// 445/139 are SMB ports handled by the dedicated smb kind below; they
	// only count as NAS evidence for a device that has other NAS traits (5000/
	// 5001/548, a NAS vendor or a file-sharing service label), so a plain
	// Windows/SMB host does not become a NAS.
	nasPorts := portsPresent(portSet, 5000, 5001, 548)
	nasFileSvc := firstSvc("smb", "cifs", "afp", "timemachine", "nfs", "dsm", "qnap")
	nasVendor := strings.Contains(modelText, "synology") || strings.Contains(modelText, "diskstation") ||
		strings.Contains(modelText, "qnap") || strings.Contains(modelText, "truenas") || strings.Contains(modelText, "freenas") ||
		strings.Contains(modelText, "unraid") || d.Type == scanner.TypeNAS
	if nasVendor || nasFileSvc != "" {
		nasPorts = mergePorts(nasPorts, portsPresent(portSet, 445, 139)...)
	}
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
	printerPorts = mergePorts(printerPorts, mdnsPortsFor("ipp", "ipps", "printer", "pdl-datastream")...)
	printerSvcResolved := svcOrMDNS("ipp", "ipps", "printer", "printer-service", "lpd", "pdl-datastream")
	if len(printerPorts) > 0 || printerSvcResolved || d.Type == scanner.TypePrinter {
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
			pickSource(len(printerPorts) > 0, printerSvcResolved, d.Type == scanner.TypePrinter),
			printerPorts, u, 0.9, "打印端口/服务或打印机类型", len(printerPorts) > 0)
		add(it)
	}
	// --- airplay (mDNS) ---
	if svcOrMDNS("airplay", "raop") {
		apPorts := mergePorts(portsPresent(portSet, 7000, 5000, 49152), mdnsPortsFor("airplay", "raop")...)
		it := newItem(base(), d, KindAirPlay, "AirPlay 投屏/音频", "airplay", "mdns",
			apPorts, nil, 0.9,
			"mDNS "+firstSvcOrMDNS("airplay", "raop")+" 服务", false)
		add(it)
	}
	// --- Apple device services (companion-link / asquic / rdlink / ...) ---
	appleSvc := firstSvcOrMDNS("companion-link", "asquic", "apple-mobile-device", "rdlink", "sleep-proxy", "touch-able", "appletv-v2", "apple_device")
	if appleSvc != "" {
		applePorts := mdnsPortsFor("companion-link", "asquic", "apple-mobile-device", "rdlink", "sleep-proxy", "touch-able", "appletv-v2")
		applePorts = mergePorts(applePorts, portsPresent(portSet, 49152, 49153, 49154)...)
		it := newItem(base(), d, KindApple, "Apple 服务 ("+appleSvc+")", "mdns", "mdns",
			applePorts, nil, 0.85, "Apple 专属 mDNS 服务（"+appleSvc+"）", false)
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
	if isOpen(22) || svcOrMDNS("ssh", "sftp-ssh") {
		sshPorts := mergePorts(portsPresent(portSet, 22), mdnsPortsFor("ssh", "sftp-ssh")...)
		if len(sshPorts) == 0 {
			sshPorts = []int{22}
		}
		primary := 22
		if !portSet[22] && len(sshPorts) > 0 {
			primary = sshPorts[0]
		}
		var u *string
		if d.IP != "" {
			sv := "ssh://" + hostForURL(d.IP) + ":" + strconv.Itoa(primary) + "/"
			u = &sv
		}
		it := newItem(base(), d, KindSSH, "SSH 远程登录", "ssh",
			pickSource(portSet[22], svcOrMDNS("ssh", "sftp-ssh"), false),
			sshPorts, u, 0.9, "22 端口或 ssh 服务标签", portSet[22])
		add(it)
	}
	// --- rdp ---
	if isOpen(3389) || svcOrMDNS("rdp", "ms-wbt-server") {
		var u *string
		if d.IP != "" {
			sv := "rdp://" + hostForURL(d.IP) + ":3389"
			u = &sv
		}
		it := newItem(base(), d, KindRDP, "远程桌面 (RDP)", "rdp",
			pickSource(portSet[3389], svcOrMDNS("rdp", "ms-wbt-server"), false),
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
	mdnsWebSvc := hasMDNS("web", "http", "https", "www")
	if len(webPortsOpen) > 0 || webSvc || mdnsWebSvc || webSvcSignalMDNS || d.HTTPTitle != "" || d.HTTPServer != "" {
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
		} else if webSvc || mdnsWebSvc || webSvcSignalMDNS {
			source = "service"
			reason = "mDNS/SSDP web 标签"
		}
		it := newItem(base(), d, KindWeb, label, "http", source,
			webPortsOpen, u, 0.8, reason, len(webPortsOpen) > 0)
		add(it)
	}
	// --- iot (homekit/hap/hue/mqtt/googlecast/spotify-connect/androidtvremote2/
	// tailremote; Apple companion-link/asquic/rdlink/sleep-proxy moved to the
	// dedicated apple kind) ---
	iotSvc := firstSvcOrMDNS("homekit", "hap", "hue", "mqtt", "googlecast", "spotify-connect", "androidtvremote2", "tailremote")
	iotPorts := mergePorts(portsPresent(portSet, 1883, 8883, 8008, 8009), mdnsPortsFor("googlecast", "homekit", "hap", "mqtt", "spotify-connect", "androidtvremote2")...)
	if iotSvc != "" || len(iotPorts) > 0 || isOpen(1883) || isOpen(8883) || isOpen(8008) || isOpen(8009) {
		label := "智能/物联网设备"
		if iotSvc != "" {
			label = "IoT (" + iotSvc + ")"
		}
		source := "mdns"
		reason := "mDNS/IoT 服务标签或端口"
		if len(iotPorts) > 0 && iotSvc == "" {
			source = "port"
		}
		it := newItem(base(), d, KindIoT, label, "mdns", source,
			iotPorts, nil, 0.7,
			reason, len(iotPorts) > 0)
		add(it)
	}
	// --- known open ports not covered above ---
	covered := map[int]bool{
		22: true, 3389: true, 631: true, 9100: true, 515: true, 1883: true, 8883: true,
		8008: true, 8009: true, 548: true, 445: true, 139: true,
		5900: true, 5901: true, 554: true, 8554: true, 11434: true, 8123: true, 32400: true, 8096: true,
		88: true, // Kerberos: macOS/computer evidence, not a user-facing service
	}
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
