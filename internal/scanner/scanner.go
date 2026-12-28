// Package scanner contains the device discovery primitives for LANtern:
// ARP table reading, active probing, passive mDNS/SSDP listening, OUI vendor
// lookup, device type inference and Wake-on-LAN.
//
// All active packet paths (ARP, raw ICMP) require CAP_NET_RAW (root in the
// container); neighbor table reading and multicast reception work without it.
package scanner

import (
	"context"
	"fmt"
)

// DeviceType classifies a device for the topology view and icon selection.
type DeviceType string

const (
	TypeRouter   DeviceType = "router"
	TypeComputer DeviceType = "computer"
	TypePhone    DeviceType = "phone"
	TypeIoT      DeviceType = "iot"
	TypePrinter  DeviceType = "printer"
	TypeNAS      DeviceType = "nas"
	TypeUnknown  DeviceType = "unknown"
)

// AllDeviceTypes lists the valid device type values.
var AllDeviceTypes = []DeviceType{
	TypeRouter, TypeComputer, TypePhone, TypeIoT, TypePrinter, TypeNAS, TypeUnknown,
}

// ValidDeviceType reports whether t is one of the known device types.
func ValidDeviceType(t DeviceType) bool {
	switch t {
	case TypeRouter, TypeComputer, TypePhone, TypeIoT, TypePrinter, TypeNAS, TypeUnknown:
		return true
	default:
		return false
	}
}

// Device is a LAN host known to LANtern. It is the canonical domain type used
// by the store and the HTTP API.
type Device struct {
	ID        int64      `json:"id"`
	MAC       string     `json:"mac"`
	IP        string     `json:"ip"`
	Hostname  string     `json:"hostname"`
	Name      string     `json:"name"` // user-assigned friendly name, may be empty
	Note      string     `json:"note"`
	Vendor    string     `json:"vendor"`
	Type      DeviceType `json:"type"`
	Online    bool       `json:"online"`
	IsGateway bool       `json:"is_gateway"`
	// IsSelf marks the host running LANtern itself ("本机"): one row on the
	// LAN network (its interface MAC/IP) and one on the tailnet (Tailscale
	// Self). Self rows are never deletable, WOL-able or merged, and are
	// linked to each other with source "self".
	IsSelf    bool     `json:"is_self,omitempty"`
	Services  []string `json:"services"`
	FirstSeen int64    `json:"first_seen"` // unix seconds, UTC
	LastSeen  int64    `json:"last_seen"`  // unix seconds, UTC

	// Statistics maintained by the monitor/store (read-only via the API).
	OnlineSince          int64 `json:"online_since"`           // start of the current online session; 0 when offline
	Disconnects          int   `json:"disconnects"`            // number of online -> offline transitions
	UptimeSeconds        int64 `json:"uptime_seconds"`         // cumulative online seconds, including the current session
	CurrentUptimeSeconds int64 `json:"current_uptime_seconds"` // current session seconds; 0 when offline

	// TypeSource is "" / "auto" for inferred types and "manual" when the user
	// pinned the type via PATCH.
	TypeSource string `json:"type_source,omitempty"`

	// Network identifies where the device was discovered: "lan" (default,
	// MAC-keyed) or "tailnet" (Tailscale peer, keyed by TailnetID).
	Network string `json:"network"`
	// TailnetID is the stable Tailscale node id (Peer.ID) for tailnet
	// devices; empty for LAN devices.
	TailnetID string `json:"tailnet_id,omitempty"`
	// TailnetDNSName is the MagicDNS name without the trailing dot.
	TailnetDNSName string `json:"tailnet_dns_name,omitempty"`
	// OS is the operating system reported by Tailscale (linux, windows,
	// macOS, iOS, android, ...). Empty for LAN devices.
	OS string `json:"os,omitempty"`
	// ExitNode reports whether the tailnet node is currently used as an exit
	// node.
	ExitNode bool `json:"exit_node,omitempty"`
	// Tags are the Tailscale ACL tags of the node.
	Tags []string `json:"tags,omitempty"`
	// CurAddr is the raw Tailscale CurAddr of a tailnet node (for example
	// "192.168.1.49:41641" for a LAN-direct connection or "" for relay).
	// Only tailnet devices carry it.
	CurAddr string `json:"cur_addr,omitempty"`
	// Link is the computed association with the linked LAN/tailnet device
	// (see docs/device-links-notes.md). Nil when the device is not linked or
	// the user manually unlinked it.
	Link *DeviceLinkView `json:"link,omitempty"`
	// LinkBlocked is true when the user manually unlinked this device from a
	// counterpart (or the pair was manually unlinked); informational.
	LinkBlocked bool `json:"link_blocked,omitempty"`

	// MergedInto is set on a secondary LAN device that is automatically or
	// manually merged into a primary duplicate device (its primary's id).
	MergedInto int64 `json:"merged_into,omitempty"`
	// MergedDevices is set on a primary device: the summaries of every
	// secondary device merged into it.
	MergedDevices []MergeDeviceSummary `json:"merged_devices,omitempty"`
	// MergeBlocked is true when the device is part of a manual "unlink"
	// (manual_blocked) pair that forbids automatic re-merging.
	MergeBlocked bool `json:"merge_blocked,omitempty"`
	// GroupOnline is true for any member of a merge group (primary or
	// secondary) when at least one member of the group is online.
	GroupOnline bool `json:"group_online,omitempty"`

	// TypeReason is a short Chinese explanation of the current type (e.g.
	// "62078 端口（苹果设备同步服务）"). Empty when no evidence exists.
	TypeReason string `json:"type_reason,omitempty"`
	// TypeConfidence is a coarse 0..1 confidence for the current type
	// (0 when unknown, 1 when manually pinned).
	TypeConfidence float64 `json:"type_confidence,omitempty"`
	// OpenPorts is the sorted list of TCP ports found open during the last
	// fingerprint pass (discovery scan only; never probed per probe round).
	OpenPorts []int `json:"open_ports"`
	// Model is the model name reported via UPnP or mDNS TXT, when available.
	Model string `json:"model,omitempty"`
	// HTTPTitle / HTTPServer / HTTPPort are captured from the header-only HTTP
	// probe during discovery scans (nil/empty until captured; HTTPPort is 0
	// when no HTTP hint exists). Used by the service catalog.
	HTTPTitle  string `json:"http_title,omitempty"`
	HTTPServer string `json:"http_server,omitempty"`
	HTTPPort   int    `json:"http_port,omitempty"`
	// PortsScannedAt is the unix second of the last successful port
	// fingerprint (startup/manual discovery scan or POST /api/services/rescan).
	// 0 means the device has never been port-scanned.
	PortsScannedAt int64 `json:"ports_scanned_at,omitempty"`
	// MDNSServices lists the DNS-SD service instances announced by the device
	// via mDNS SRV records (service label, SRV port and instance name), merged
	// across sightings. nil/empty when no SRV was observed.
	MDNSServices []MDNSServiceInstance `json:"mdns_services,omitempty"`
}

// MDNSServiceInstance is one DNS-SD service instance learned from mDNS SRV
// records: the service label (e.g. "ssh", "companion-link", "http"), the SRV
// port and the instance name (the first label of the DNS-SD instance name).
type MDNSServiceInstance struct {
	Service string `json:"service"`
	Port    int    `json:"port,omitempty"`
	Name    string `json:"name,omitempty"`
}

// Device network values.
const (
	NetworkLAN     = "lan"
	NetworkTailnet = "tailnet"
)

// NormalizeNetwork maps empty/unknown values to NetworkLAN.
func NormalizeNetwork(n string) string {
	if n == NetworkTailnet {
		return NetworkTailnet
	}
	return NetworkLAN
}

// IsTailnet reports whether the device belongs to the Tailscale tailnet.
func (d Device) IsTailnet() bool { return d.Network == NetworkTailnet }

// DisplayName returns the best available human-readable name for the device.
func (d Device) DisplayName() string {
	switch {
	case d.Name != "":
		return d.Name
	case d.Hostname != "":
		return d.Hostname
	case d.IP != "":
		return d.IP
	default:
		return d.MAC
	}
}

// Observation is a single sighting reported by a scanner component (ARP,
// neighbor table, mDNS, SSDP) or by a manual/startup scan.
type Observation struct {
	MAC          string
	IP           string
	Hostname     string
	HostnameHint string // classification hint not stored as the primary hostname (reverse PTR, NetBIOS)
	Vendor       string
	Model        string
	Services     []string
	Type         DeviceType // optional type hint from the source
	IsGateway    bool       // hint: this device is the gateway
	// Confirmed means the observation is positive proof that the device is
	// reachable right now (ARP reply, multicast packet, reachable neighbor
	// entry). A stale neighbor-table entry is not confirmed.
	Confirmed bool
	// MDNSServices carries DNS-SD service instances (SRV port + instance
	// name) from mDNS sightings; merged into Device.MDNSServices on ingest.
	MDNSServices []MDNSServiceInstance
	// Source identifies where the observation came from, e.g. "arp",
	// "neighbor", "mdns", "ssdp", "scan", "probe". Stored in event details.
	Source string
}

// Scanner discovers devices or services on the local network.
type Scanner interface {
	// Name identifies the discovery mechanism (e.g. "arp", "mdns", "ssdp").
	Name() string
	// Scan performs one pass and returns the observations it found.
	Scan(ctx context.Context) ([]Observation, error)
}

// WakeOnLAN sends a magic packet to wake the device with the given MAC.
type WakeOnLAN interface {
	Wake(ctx context.Context, mac string) error
}

// ErrCapabilityUnavailable is returned when an operation needs a network
// capability that is missing (for example raw sockets without CAP_NET_RAW).
var ErrCapabilityUnavailable = fmt.Errorf("scanner: capability unavailable")
