package scanner

import (
	"strings"
)

// InferType guesses a device type from the available signals. Callers that
// want to preserve manual overrides should only apply it to auto-inferred
// devices.
//
// Precedence: gateway > printer > NAS > phone > computer > IoT > unknown.
func InferType(gateway bool, hostname, vendor string, services []string) DeviceType {
	if gateway {
		return TypeRouter
	}
	h := strings.ToLower(strings.TrimSpace(hostname))
	v := strings.ToLower(strings.TrimSpace(vendor))
	svcs := normalizeServices(services)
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

	// Printers: IPP / printer services or obvious names/vendors.
	if hasSvc("ipp", "ipps", "printer", "printer-service", "lpd", "ipp-usb") {
		return TypePrinter
	}
	if containsAny(h, "printer", "mfp", "laserjet", "officejet", "deskjet", "epson", "brother", "canon") ||
		containsAny(v, "epson", "brother", "lexmark", "xerox", "kyocera", "ricoh") {
		return TypePrinter
	}

	// NAS: SMB / AFP / TimeMachine services or NAS vendors.
	if hasSvc("smb", "cifs", "afp", "timemachine", "dsm", "qnap") {
		return TypeNAS
	}
	if containsAny(v, "synology", "qnap", "western digital", "asustor", "terramaster", "buffalo") ||
		containsAny(h, "synology", "diskstation", "qnap", "nas") {
		return TypeNAS
	}

	// Phones / tablets.
	if hasSvc("companion-link", "rdlink", "phone") {
		return TypePhone
	}
	if containsAny(h, "iphone", "ipad", "android", "pixel", "galaxy", "phone", "redmi", "oneplus", "huawei-mate", "huawei-nova") {
		return TypePhone
	}

	// Computers: workstation service (macOS/Linux) or computer-ish names.
	if hasSvc("workstation", "rdp") {
		return TypeComputer
	}
	if containsAny(h, "desktop", "laptop", "workstation", "macbook", "imac", "linux", "ubuntu", "debian", "thinkpad", "windows", "x99", "-pc") ||
		(h == "pc") {
		return TypeComputer
	}

	// IoT: cast / airplay / smart-home services and TV-ish names.
	if hasSvc("googlecast", "airplay", "raop", "homekit", "hue", "mqtt", "spotify-connect") {
		return TypeIoT
	}
	if containsAny(h, "bravia", "chromecast", "appletv", "apple-tv", "firetv", "roku", "sonos", "speaker", "echo", "alexa", "nest", "camera", "doorbell", "vacuum", "roborock", "mijia") {
		return TypeIoT
	}
	if containsAny(v, "sonos", "roku", "espressif", "tuya", "shelly", "signify", "philips lighting", "sonoff", "amazon technologies") {
		return TypeIoT
	}
	if containsAny(v, "google") && containsAny(h, "tv", "cast", "nest", "home", "speaker") {
		return TypeIoT
	}
	return TypeUnknown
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
