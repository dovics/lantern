package monitor

// Capability reports whether one network primitive is usable and, when not,
// why it is degraded.
type Capability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
}

// TailscaleCapability reports whether Tailscale tailnet discovery is active.
// Tailscale is an optional enhancement: Available=false never makes
// Capabilities.Degraded true and is never listed in Capabilities.Reasons.
type TailscaleCapability struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// NodeCount is the number of tailnet peer nodes discovered (excludes the
	// local node itself).
	NodeCount int `json:"node_count"`
	// Tailnet is the tailnet name / MagicDNS suffix, when known.
	Tailnet string `json:"tailnet,omitempty"`
}

// Capabilities is the self-check result reported by /api/health and
// /api/system. When any core primitive is missing LANtern runs in degraded
// mode: neighbor table + multicast + TCP fallback still work, but active ARP
// sweeps and raw ICMP probing are disabled.
type Capabilities struct {
	ARP       Capability          `json:"arp"`
	ICMP      Capability          `json:"icmp"`
	Neighbor  Capability          `json:"neighbor"`
	MDNS      Capability          `json:"mdns"`
	SSDP      Capability          `json:"ssdp"`
	TCPProbe  Capability          `json:"tcp_probe"`
	UPnP      Capability          `json:"upnp"`
	Tailscale TailscaleCapability `json:"tailscale"`
	RawSocket bool                `json:"raw_sockets"` // ARP or ICMP raw socket usable
	Degraded  bool                `json:"degraded"`
	Reasons   []string            `json:"reasons,omitempty"`
}
