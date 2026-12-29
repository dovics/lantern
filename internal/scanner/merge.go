package scanner

// Merge sources and confidence values exposed on Device.MergedDevices and the
// device_merges table.
const (
	MergeSourceAutoModelHostname    = "auto_model_hostname"
	MergeSourceAutoHostnameServices = "auto_hostname_services"
	MergeSourceAutoModelServices    = "auto_model_services"
	MergeSourceAutoHostname         = "auto_hostname"
	MergeSourceManual               = "manual"

	MergeConfidenceStrong = "strong"
	MergeConfidenceWeak   = "weak"
)

// MergeDeviceSummary is the compact view of a secondary (merged) LAN device
// listed in a primary device's MergedDevices. It carries no Link/MergedDevices
// of its own (no recursion); a tailnet association of the member is exposed
// through HasTailnetLink / LinkedTailnetDevice.
type MergeDeviceSummary struct {
	ID       int64      `json:"id"`
	Network  string     `json:"network"`
	IP       string     `json:"ip"`
	MAC      string     `json:"mac,omitempty"`
	Hostname string     `json:"hostname"`
	Name     string     `json:"name"`
	Online   bool       `json:"online"`
	OS       string     `json:"os,omitempty"`
	Type     DeviceType `json:"type"`
	Vendor   string     `json:"vendor,omitempty"`
	Services []string   `json:"services,omitempty"`
	// IsSelf marks the LANtern host's own record (never merged).
	IsSelf bool `json:"is_self,omitempty"`

	// Merge evidence for this member (from the device_merges row).
	MergeSource     string `json:"merge_source,omitempty"`
	MergeConfidence string `json:"merge_confidence,omitempty"`
	MergeReason     string `json:"merge_reason,omitempty"`

	// HasTailnetLink is true when this merged member itself has an active
	// LAN <-> Tailnet link (Device.Link pointing at a tailnet device).
	HasTailnetLink bool `json:"has_tailnet_link,omitempty"`
	// LinkedTailnetDevice is the compact summary of that tailnet device when
	// HasTailnetLink is true.
	LinkedTailnetDevice *LinkedDeviceSummary `json:"linked_tailnet_device,omitempty"`
}
