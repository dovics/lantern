package scanner

import (
	"fmt"
	"sort"
	"strings"
)

// HTTPHint is a lightweight HTTP fingerprint captured from a device (one GET /
// request, headers + <title> only; no redirects, no credentials).
type HTTPHint struct {
	Port   int    `json:"port"`
	Status int    `json:"status"`
	Server string `json:"server,omitempty"`
	Realm  string `json:"realm,omitempty"`
	Title  string `json:"title,omitempty"`
}

// ClassifyInput carries every signal LANtern has about a device when inferring
// its type. All fields except Gateway are optional.
type ClassifyInput struct {
	MAC      string
	Gateway  bool
	Hostname string
	// HostnameHint is an additional hostname candidate (reverse DNS PTR, mDNS
	// reverse PTR, NetBIOS NBSTAT) used as a classification hint even when it
	// is not stored as the primary hostname.
	HostnameHint string
	Vendor       string
	Model        string
	Services     []string
	OpenPorts    []int
	HTTP         []HTTPHint
}

// Classification is the outcome of device type inference: the type, a short
// Chinese explanation of the deciding evidence, and a coarse confidence in
// [0,1] (0 for unknown).
type Classification struct {
	Type       DeviceType
	Reason     string
	Confidence float64
}

// InferType guesses a device type from the available signals. Callers that
// want to preserve manual overrides should only apply it to auto-inferred
// devices.
//
// Precedence: gateway/IGD/router > explicit printer/phone/IoT service or port
// features > NAS vendor/ports > computer remote-management ports > HTTP
// fingerprints > hostname/model keywords > strong type vendors > generic
// ports / broad services > weak vendor heuristics > unknown.
func InferType(gateway bool, hostname, vendor string, services []string) DeviceType {
	return Classify(ClassifyInput{Gateway: gateway, Hostname: hostname, Vendor: vendor, Services: services}).Type
}

// Classify returns the inferred device type (never empty; TypeUnknown if no
// rule matched), a short Chinese explanation of the deciding evidence and a
// coarse confidence.
func Classify(in ClassifyInput) Classification {
	res := classify(in)
	if res.Type == "" {
		res.Type = TypeUnknown
	}
	return res
}

func classify(in ClassifyInput) Classification {
	hit := func(t DeviceType, conf float64, reason string) Classification {
		return Classification{Type: t, Reason: reason, Confidence: conf}
	}
	_ = hit
	h := strings.ToLower(strings.TrimSpace(in.Hostname))
	hh := strings.ToLower(strings.TrimSpace(in.HostnameHint))
	v := strings.ToLower(strings.TrimSpace(in.Vendor))
	m := strings.ToLower(strings.TrimSpace(in.Model))
	svcs := normalizeServices(in.Services)
	ports := normalizePorts(in.OpenPorts)
	hasSvc := func(names ...string) bool {
		for _, s := range svcs {
			for _, n := range names {
				if s == n {
					return true
				}
			}
		}
		return false
	}
	hasPort := func(ps ...int) bool {
		for _, p := range ports {
			for _, n := range ps {
				if p == n {
					return true
				}
			}
		}
		return false
	}
	portLabel := func(ps ...int) string {
		var hit []string
		for _, p := range ps {
			for _, q := range ports {
				if q == p {
					hit = append(hit, fmt.Sprintf("%d", p))
					break
				}
			}
		}
		return strings.Join(hit, "/")
	}
	anyText := func(subs ...string) string {
		for _, txt := range []string{h, hh, m} {
			if txt != "" && containsAny(txt, subs...) {
				return txt
			}
		}
		return ""
	}

	// 1. Gateway / router / network gear that answers as an IGD.
	if in.Gateway {
		return hit(TypeRouter, 1.0, "默认网关（路由器）")
	}
	if hasSvc("igd", "wan-ip-connection", "layer3-forwarding", "network-sync-service") {
		return hit(TypeRouter, 0.95, "UPnP IGD/网络同步服务（路由器或组网设备）")
	}
	if isRouterHostname(h) || isRouterHostname(hh) || isRouterModel(m) {
		return hit(TypeRouter, 0.8, "名称/型号为路由器设备")
	}
	if isNetworkVendor(v) && (hasPort(80, 443) || isRouterHostname(h+hh)) && !isHostAdapterVendor(v) {
		return hit(TypeRouter, 0.65, "网络设备厂商且开放 Web 管理端口或路由器命名")
	}

	// 2. Explicit, high-confidence port/service/HTTP fingerprints.
	if hasPort(9100, 631, 515) || hasSvc("ipp", "ipps", "printer", "printer-service", "lpd", "ipp-usb", "pdl-datastream") {
		return hit(TypePrinter, 0.95, "打印端口/服务（"+firstNonEmptySvc(svcs, "ipp", "printer", "lpd", "pdl-datastream")+"）")
	}
	if hint := httpPrinterHint(in.HTTP); hint != "" {
		return hit(TypePrinter, 0.85, hint)
	}

	if hasPort(62078) {
		return hit(TypePhone, 0.95, "62078 端口（苹果设备同步服务）")
	}
	if hasSvc("companion-link", "rdlink") {
		return hit(TypePhone, 0.95, "mDNS 配对服务（"+firstNonEmptySvc(svcs, "companion-link", "rdlink")+"，iPhone/iPad）")
	}
	if hasSvc("phone") {
		return hit(TypePhone, 0.9, "mDNS 服务 phone")
	}

	// Hostname / model keywords (strong when explicit: iPhone/iPad, printer, NAS, computer names).
	if anyText("printer", "mfp", "laserjet", "officejet", "deskjet", "epson", "brother", "canon") != "" {
		return hit(TypePrinter, 0.8, "名称/型号含打印机关键字")
	}
	if anyText("synology", "diskstation", "qnap", "nas", "truenas", "freenas", "unraid", "omv") != "" {
		return hit(TypeNAS, 0.8, "名称/型号含 NAS 关键字")
	}
	if anyText("iphone", "ipad", "android", "pixel", "galaxy", "phone", "redmi", "oneplus", "huawei-mate", "huawei-nova", "mate-") != "" {
		return hit(TypePhone, 0.85, "名称含手机/平板关键字")
	}
	if anyText("desktop", "laptop", "workstation", "macbook", "imac", "linux", "ubuntu", "debian", "thinkpad", "windows", "x99", "-pc") != "" || h == "pc" || hh == "pc" {
		return hit(TypeComputer, 0.8, "名称含电脑关键字")
	}
	if anyText("bravia", "chromecast", "appletv", "apple-tv", "firetv", "roku", "sonos", "speaker", "echo", "alexa", "nest", "camera", "doorbell", "vacuum", "roborock", "mijia") != "" {
		return hit(TypeIoT, 0.85, "名称/型号含智能设备关键字")
	}

	if isNASVendor(v) {
		return hit(TypeNAS, 0.9, "NAS 厂商（"+strings.TrimSpace(in.Vendor)+"）")
	}
	if hasPort(32400, 8096, 4533) {
		return hit(TypeNAS, 0.85, "媒体服务器端口 "+portLabel(32400, 8096, 4533))
	}
	// SMB/AFP/TimeMachine advertise file sharing. Apple computers use AFP/SMB
	// too, so only treat them as NAS when the vendor is not a computer maker
	// with other computer evidence or an Apple device.
	if hasSvc("timemachine", "dsm", "qnap", "cifs", "nfs") {
		return hit(TypeNAS, 0.9, "文件共享服务（"+firstNonEmptySvc(svcs, "timemachine", "dsm", "qnap", "cifs", "nfs")+"）")
	}
	if hasSvc("smb", "afp") && !isAppleVendor(v) && !hasPort(22, 3389, 5900, 5985) {
		return hit(TypeNAS, 0.75, "文件共享服务（"+firstNonEmptySvc(svcs, "smb", "afp")+"）")
	}

	if hasPort(8008, 8009) || hasSvc("googlecast") {
		return hit(TypeIoT, 0.9, "Google Cast 投屏端口/服务")
	}
	if hasSvc("androidtvremote2", "airplay", "raop", "homekit", "hap", "hue", "mqtt", "spotify-connect", "sleep-proxy") {
		return hit(TypeIoT, 0.85, "智能家居/媒体 mDNS 服务（"+firstNonEmptySvc(svcs, "androidtvremote2", "airplay", "raop", "homekit", "hap", "hue", "mqtt", "spotify-connect")+"）")
	}
	if hasPort(1883, 8883) {
		return hit(TypeIoT, 0.85, "MQTT 端口（智能家居/IoT）")
	}

	// Remote-administration / macOS service ports: strong computer evidence
	// (NAS vendors were already handled above).
	if ev := computerPortEvidence(ports); ev != "" {
		return hit(TypeComputer, 0.85, ev)
	}
	if hint := httpComputerHint(in.HTTP); hint != "" {
		return hit(TypeComputer, 0.8, hint)
	}

	// Vendor heuristics.
	if isPrinterVendor(v) {
		return hit(TypePrinter, 0.8, "打印机厂商（"+strings.TrimSpace(in.Vendor)+"）")
	}
	if isIoTStrongVendor(v) {
		return hit(TypeIoT, 0.85, "IoT/智能家居厂商（"+strings.TrimSpace(in.Vendor)+"）")
	}
	if isComputerVendor(v) && !isAppleVendor(v) {
		return hit(TypeComputer, 0.7, "电脑厂商（"+strings.TrimSpace(in.Vendor)+"）")
	}

	// Broad service hints.
	if hasSvc("workstation", "rdp", "ssh", "sftp-ssh", "smb", "afp") {
		return hit(TypeComputer, 0.8, "mDNS 服务（"+firstNonEmptySvc(svcs, "workstation", "rdp", "ssh", "sftp-ssh", "smb", "afp")+"）")
	}

	// Apple and other ambiguous vendors.
	if containsAny(v, "huawei device") && !isNetworkVendor(v) || containsAny(v, "huawei device") && !hasPort(80, 443) {
		// Huawei's consumer-device OUI ("Huawei Device") is phones/tablets/watches.
		return hit(TypePhone, 0.5, "Huawei Device 厂商（消费设备，倾向手机/平板）")
	}
	if isAppleVendor(v) {
		// No phone/computer-specific evidence: phone/tablet is the most common
		// household Apple device.
		return hit(TypePhone, 0.5, "Apple 厂商（未发现电脑特征，倾向手机/平板）")
	}
	if isIoTAmbiguousVendor(v) {
		if isNetworkVendor(v) {
			return hit(TypeIoT, 0.55, "消费电子/网络厂商（"+strings.TrimSpace(in.Vendor)+"）")
		}
		return hit(TypeIoT, 0.55, "消费电子厂商（"+strings.TrimSpace(in.Vendor)+"）")
	}

	// Random MAC: nothing beyond the local-admin bit.
	if IsLocallyAdministered(in.MAC) || v == strings.ToLower(RandomMACVendor) {
		if hint := httpDeviceHint(in.HTTP); hint != "" {
			return hit(TypeUnknown, 0.0, hint)
		}
		return hit(TypeUnknown, 0.0, "随机 MAC（手机/物联网设备常见），证据不足")
	}
	if hint := httpDeviceHint(in.HTTP); hint != "" {
		return hit(TypeUnknown, 0.0, hint)
	}
	return hit(TypeUnknown, 0.0, "")
}

// --- helper rule sets ---

func normalizePorts(ports []int) []int {
	out := make([]int, 0, len(ports))
	seen := map[int]bool{}
	for _, p := range ports {
		if p > 0 && p <= 65535 && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Ints(out)
	return out
}

func firstNonEmptySvc(svcs []string, names ...string) string {
	for _, n := range names {
		for _, s := range svcs {
			if s == n {
				return s
			}
		}
	}
	if len(svcs) > 0 {
		return svcs[0]
	}
	return ""
}

func isRouterHostname(s string) bool {
	return containsAny(s, "router", "gateway", "igd", "光猫", "路由", "mesh", "deco", "velop", "orbi")
}

func isRouterModel(s string) bool {
	return containsAny(s, "router", "gateway", "internetgateway", "echolife", "hg8", "hs8")
}

// vendorWordMatch reports whether v contains any token as a word/phrase
// boundary match (" hp" or prefix "hp ", etc.). It is intentionally simpler:
// each token is matched with leading/trailing non-alphanumeric boundaries.
func vendorWordMatch(v string, tokens ...string) bool {
	if v == "" {
		return false
	}
	padded := " " + v + " "
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		needle := " " + tok
		idx := 0
		for {
			i := strings.Index(padded[idx:], needle)
			if i < 0 {
				break
			}
			end := idx + i + len(needle)
			if end >= len(padded) {
				return true
			}
			c := padded[end]
			if !(c >= 'a' && c <= 'z') && !(c >= '0' && c <= '9') {
				return true
			}
			idx = idx + i + 1
		}
	}
	return false
}

func isPrinterVendor(v string) bool {
	// HP's enterprise networking business (Aruba / HPE) is not printing gear.
	if containsAny(v, "aruba", "hewlett packard enterprise", "procurve", "3com") {
		return false
	}
	return vendorWordMatch(v, "hp", "hewlett", "hewlett-packard", "canon", "epson", "seiko epson", "brother", "xerox", "ricoh", "kyocera", "lexmark", "pantum", "deli")
}

func isNASVendor(v string) bool {
	return containsAny(v, "synology", "qnap", "western digital", "asustor", "terramaster", "buffalo", "drobo", "ugreen")
}

func isIoTStrongVendor(v string) bool {
	return containsAny(v, "espressif", "tuya", "shelly", "signify", "philips lighting", "philips hue", "sonos", "roku", "amazon technologies", "sonoff", "eufy", "wyze", "lifx", "yeelight", "aqara", "lumi united", "broadlink", "hikvision", "dahua", "ecobee", "nest labs", "blink", "silabs", "nordic semiconductor", "roborock")
}

func isComputerVendor(v string) bool {
	if isPrinterVendor(v) || isNetworkVendor(v) || isIoTStrongVendor(v) || isNASVendor(v) {
		return false
	}
	if vendorWordMatch(v, "hp", "hewlett", "hewlett-packard") {
		return true
	}
	// Intel/NVIDIA/Realtek OUIs are NIC/chipset vendors present in many non-PC
	// devices; they are intentionally not treated as computer evidence here
	// (Intel + 22/3389 is caught by computerPortEvidence instead).
	return containsAny(v, "raspberry pi", "asrock", "micro-star", "gigabyte", "dell", "lenovo", "asustek", "asus", "framework", "system76", "supermicro", "vmware", "qemu", "parallels", "xensource", "apple")
}

// isHostAdapterVendor reports vendors that make both network gear and PC
// components/peripherals (avoid router-by-vendor false positives).
func isHostAdapterVendor(v string) bool {
	return containsAny(v, "intel", "realtek", "apple", "samsung", "lg electronics", "sony", "xiaomi", "huawei device", "honor", "oneplus", "oppo", "vivo", "meizu")
}

func isNetworkVendor(v string) bool {
	return containsAny(v, "tp-link", "tenda", "netgear", "ubiquiti", "cisco", "zyxel", "d-link", "dlink", "mikrotik", "aruba", "commscope", "ruijie", "h3c", "mercury", "gl technologies", "gl.inet", "huawei", "zte", "fiberhome", "sercomm", "actiontec", "avm", "fritz")
}

func isAppleVendor(v string) bool {
	return strings.Contains(v, "apple")
}

func isIoTAmbiguousVendor(v string) bool {
	return containsAny(v, "samsung", "lg electronics", "sony", "tcl", "hisense", "xiaomi", "google", "huawei", "huawei device", "dji", "anker", "baseus", "bosch", "siemens", "midea", "haier", "gree")
}

// computerPortEvidence maps remote-management and UNIX/Apple desktop service
// ports to a computer explanation.
func computerPortEvidence(ports []int) string {
	set := map[int]bool{}
	for _, p := range ports {
		set[p] = true
	}
	collect := func(ps ...int) []string {
		var hits []string
		for _, p := range ps {
			if set[p] {
				hits = append(hits, fmt.Sprintf("%d", p))
			}
		}
		return hits
	}
	if hits := collect(22, 3389, 5900, 5985); len(hits) > 0 {
		return "开放远程管理端口 " + strings.Join(hits, "/")
	}
	// 88 Kerberos, 548 AFP, 3689 DAAP: macOS / general-purpose computer.
	if hits := collect(88, 548, 3689); len(hits) > 0 {
		return "开放 macOS/文件共享端口 " + strings.Join(hits, "/")
	}
	return ""
}

func httpPrinterHint(hints []HTTPHint) string {
	for _, h := range hints {
		blob := strings.ToLower(h.Title + " " + h.Server + " " + h.Realm)
		if containsAny(blob, "printer", "laserjet", "officejet", "deskjet", "mfp") {
			return "HTTP 管理页为打印机特征"
		}
	}
	return ""
}

func httpComputerHint(hints []HTTPHint) string {
	for _, h := range hints {
		srv := strings.ToLower(h.Server)
		realm := strings.ToLower(h.Realm)
		title := strings.ToLower(h.Title)
		switch {
		case containsAny(realm, "everything"):
			return "HTTP Everything（Windows 文件检索服务）"
		case containsAny(srv, "microsoft", "iis", "http.sys", "windows"):
			return "HTTP 服务为 Windows/Microsoft 特征"
		case containsAny(title, "everything", "iis windows server", "windows server"):
			return "HTTP 标题为 Windows 特征"
		}
	}
	return ""
}

func httpDeviceHint(hints []HTTPHint) string {
	for _, h := range hints {
		if h.Status > 0 && (h.Port == 80 || h.Port == 443) {
			return "随机 MAC，但开放 HTTP 管理页"
		}
	}
	return ""
}

// InferTailnetType guesses a device type for a Tailscale node from the OS and
// hostname reported by tailscaled. OS is authoritative for the common cases
// (iOS/Android -> phone, macOS/Windows/Linux -> computer); otherwise the
// regular hostname heuristic is used, defaulting to computer since tailnet
// peers are almost always personal machines.
func InferTailnetType(osName, hostname string) DeviceType {
	switch strings.ToLower(strings.TrimSpace(osName)) {
	case "ios", "ipados", "android":
		return TypePhone
	case "macos", "windows", "linux", "freebsd", "openbsd", "chromeos":
		return TypeComputer
	}
	if t := InferType(false, hostname, "", nil); t != TypeUnknown {
		return t
	}
	return TypeComputer
}

func normalizeServices(services []string) []string {
	out := make([]string, 0, len(services))
	for _, s := range services {
		s = strings.ToLower(strings.TrimSpace(s))
		s = strings.TrimSuffix(s, ".")
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if sub != "" && strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// MergeServices returns the union of existing and new service labels, with
// case-insensitive de-duplication and stable ordering (existing first).
func MergeServices(existing, added []string) []string {
	out := make([]string, 0, len(existing)+len(added))
	seen := map[string]bool{}
	add := func(list []string) {
		for _, s := range list {
			s = strings.TrimSpace(s)
			if s == "" {
				continue
			}
			key := strings.ToLower(s)
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, s)
		}
	}
	add(existing)
	add(added)
	return out
}
