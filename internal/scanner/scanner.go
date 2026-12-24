// Package scanner contains the device discovery primitives for LANtern:
// ARP table reading, active probing, and passive mDNS/SSDP listening.
//
// Phase 0 validation of the underlying network capabilities on x99 is tracked
// separately; this package currently only defines the shared domain types and
// the interfaces the monitor and API layers will program against.
package scanner

import "context"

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
	Services  []string   `json:"services"`
	FirstSeen int64      `json:"first_seen"` // unix seconds, UTC
	LastSeen  int64      `json:"last_seen"`  // unix seconds, UTC
}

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

// Observation is a single sighting reported by a Scanner implementation.
type Observation struct {
	MAC      string
	IP       string
	Hostname string
	Services []string
}

// Scanner discovers devices or services on the local network. Phase 1
// implementations will cover ARP, active probing, mDNS and SSDP.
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
