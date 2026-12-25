package scanner

import (
	"bytes"
	"encoding/xml"
	"strings"
)

// SSDPResponse is a parsed SSDP search response ("HTTP/1.1 200 OK") or NOTIFY.
type SSDPResponse struct {
	IsNotify bool
	Status   int
	ST       string // search target / NT
	USN      string
	Location string
	Server   string
	MaxAge   string
}

// ParseSSDPMessage parses an SSDP response or NOTIFY datagram. It returns
// ok=false for messages that are not SSDP responses/notifications (e.g. other
// clients' M-SEARCH requests).
func ParseSSDPMessage(raw []byte) (SSDPResponse, bool) {
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 {
		return SSDPResponse{}, false
	}
	first := strings.TrimSpace(lines[0])
	var out SSDPResponse
	switch {
	case strings.HasPrefix(strings.ToUpper(first), "NOTIFY "):
		out.IsNotify = true
	case strings.HasPrefix(strings.ToUpper(first), "HTTP/1.1 200"), strings.HasPrefix(strings.ToUpper(first), "HTTP/1.0 200"):
		out.Status = 200
	case strings.HasPrefix(strings.ToUpper(first), "M-SEARCH "):
		return SSDPResponse{}, false // requests from other clients
	default:
		return SSDPResponse{}, false
	}
	headers := map[string]string{}
	for _, line := range lines[1:] {
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		headers[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	out.ST = firstNonEmpty(headers["st"], headers["nt"])
	out.USN = headers["usn"]
	out.Location = headers["location"]
	out.Server = headers["server"]
	out.MaxAge = headers["cache-control"]
	if out.Location == "" && out.USN == "" {
		return SSDPResponse{}, false
	}
	return out, true
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

// BuildMSearch builds an SSDP M-SEARCH request datagram for target st with the
// given MX (seconds to delay responses; 1..5 is typical).
func BuildMSearch(st string, mx int) []byte {
	if mx < 1 {
		mx = 1
	}
	if mx > 5 {
		mx = 5
	}
	var b bytes.Buffer
	b.WriteString("M-SEARCH * HTTP/1.1\r\n")
	b.WriteString("HOST: 239.255.255.250:1900\r\n")
	b.WriteString(`MAN: "ssdp:discover"` + "\r\n")
	b.WriteString("MX: ")
	b.WriteByte(byte('0' + mx))
	b.WriteString("\r\n")
	b.WriteString("ST: " + st + "\r\n")
	b.WriteString("\r\n")
	return b.Bytes()
}

// UPnPDeviceDescription is the subset of a UPnP device description document
// LANtern uses for host naming and service discovery.
type UPnPDeviceDescription struct {
	FriendlyName     string
	Manufacturer     string
	ModelName        string
	ModelDescription string
	DeviceType       string
	UDN              string
	Services         []string // raw serviceType URNs
	DeviceTypes      []string // raw deviceType URNs (root + embedded devices)
	IsIGD            bool
}

type xmlDevice struct {
	DeviceType       string      `xml:"deviceType"`
	FriendlyName     string      `xml:"friendlyName"`
	Manufacturer     string      `xml:"manufacturer"`
	ModelName        string      `xml:"modelName"`
	ModelDescription string      `xml:"modelDescription"`
	UDN              string      `xml:"UDN"`
	Services         []xmlSvc    `xml:"serviceList>service"`
	Devices          []xmlDevice `xml:"deviceList>device"`
}

type xmlSvc struct {
	ServiceType string `xml:"serviceType"`
	ServiceID   string `xml:"serviceId"`
}

type xmlRoot struct {
	XMLName xml.Name  `xml:"root"`
	Device  xmlDevice `xml:"device"`
}

// ParseUPnPDeviceDescription parses a UPnP device description XML document.
func ParseUPnPDeviceDescription(raw []byte) (UPnPDeviceDescription, error) {
	var root xmlRoot
	if err := xml.Unmarshal(raw, &root); err != nil {
		return UPnPDeviceDescription{}, err
	}
	out := UPnPDeviceDescription{
		FriendlyName:     strings.TrimSpace(root.Device.FriendlyName),
		Manufacturer:     strings.TrimSpace(root.Device.Manufacturer),
		ModelName:        strings.TrimSpace(root.Device.ModelName),
		ModelDescription: strings.TrimSpace(root.Device.ModelDescription),
		DeviceType:       strings.TrimSpace(root.Device.DeviceType),
		UDN:              strings.TrimSpace(root.Device.UDN),
	}
	var walk func(d xmlDevice)
	walk = func(d xmlDevice) {
		if dt := strings.TrimSpace(d.DeviceType); dt != "" {
			out.DeviceTypes = append(out.DeviceTypes, dt)
		}
		for _, s := range d.Services {
			if st := strings.TrimSpace(s.ServiceType); st != "" {
				out.Services = append(out.Services, st)
			}
		}
		for _, child := range d.Devices {
			walk(child)
		}
	}
	walk(root.Device)
	out.IsIGD = strings.Contains(strings.ToLower(root.Device.DeviceType), "internetgatewaydevice")
	return out, nil
}

// SSDPURNLabel returns a short human label for a UPnP device/service URN.
// Examples: "urn:schemas-upnp-org:device:InternetGatewayDevice:1" -> "igd",
// "urn:schemas-upnp-org:service:WANIPConnection:1" -> "wanip-connection".
func SSDPURNLabel(urn string) string {
	urn = strings.TrimSpace(strings.TrimSuffix(urn, ":"))
	parts := strings.Split(urn, ":")
	// urn:schemas-upnp-org:device:Name:1 or urn:schemas-upnp-org:service:Name:1
	if len(parts) < 5 {
		return ""
	}
	name := parts[3]
	label := camelToKebab(name)
	switch label {
	case "internet-gateway-device":
		return "igd"
	case "wanip-connection":
		return "wan-ip-connection"
	case "wan-ip-connection", "layer3-forwarding":
		return label
	case "wan-common-interface-config", "wan-ppp-connection", "wan-device", "wan-connection-device":
		return ""
	default:
		return label
	}
}

// camelToKebab splits CamelCase / acronym names into lower-case kebab:
// "WANIPConnection" -> "wanip-connection", "Layer3Forwarding" -> "layer3-forwarding".
func camelToKebab(name string) string {
	var b strings.Builder
	for i, r := range name {
		if r >= 'A' && r <= 'Z' {
			if i > 0 {
				prev := rune(name[i-1])
				prevLower := prev >= 'a' && prev <= 'z'
				prevDigit := prev >= '0' && prev <= '9'
				nextLower := i+1 < len(name) && name[i+1] >= 'a' && name[i+1] <= 'z'
				if prevLower || prevDigit || (nextLower && i > 1 && name[i-1] >= 'A' && name[i-1] <= 'Z') {
					b.WriteByte('-')
				}
			}
			b.WriteRune(r + ('a' - 'A'))
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
