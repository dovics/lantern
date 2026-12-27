package scanner

// Link sources and confidence values exposed in Device.Link and the
// device_links table.
const (
	LinkSourceAutoCurAddr  = "auto_cur_addr"
	LinkSourceAutoHostname = "auto_hostname"
	LinkSourceAutoSimilar  = "auto_similar"
	LinkSourceManual       = "manual"

	LinkConfidenceStrong = "strong"
	LinkConfidenceWeak   = "weak"
)

// LinkedDeviceSummary is the compact view of the device on the other side of
// a link. It is embedded in Device.Link so a merged (LAN + tailnet) device can
// be rendered from a single /api/devices response without recursion.
type LinkedDeviceSummary struct {
	ID       int64      `json:"id"`
	Network  string     `json:"network"`
	IP       string     `json:"ip"`
	MAC      string     `json:"mac,omitempty"`
	Hostname string     `json:"hostname"`
	Name     string     `json:"name"`
	Online   bool       `json:"online"`
	OS       string     `json:"os,omitempty"`
	Type     DeviceType `json:"type"`
}

// DeviceLinkView is the association of a device with its linked counterpart,
// exposed as Device.Link in /api/devices, SSE device events and exports.
type DeviceLinkView struct {
	ID             int64               `json:"id"`
	Source         string              `json:"source"`
	Confidence     string              `json:"confidence"`
	Reason         string              `json:"reason"`
	LinkedDeviceID int64               `json:"linked_device_id"`
	LinkedDevice   LinkedDeviceSummary `json:"linked_device"`
}
