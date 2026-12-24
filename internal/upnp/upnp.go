// Package upnp wraps the UPnP IGD control channel used to enumerate and
// manage port mappings on the home router (a Huawei optical modem whose only
// reliable control interface is UPnP).
//
// Phase 1 will implement Client on top of github.com/huin/goupnp. This file
// defines the minimal types and interface placeholder.
package upnp

import "context"

// PortMapping is one port forwarding entry, either reported by the router's
// IGD or stored in LANtern's database.
type PortMapping struct {
	ID            int64  `json:"id"`
	DeviceID      *int64 `json:"device_id,omitempty"`
	Name          string `json:"name"`     // description
	Protocol      string `json:"protocol"` // "TCP" | "UDP"
	ExternalPort  int    `json:"external_port"`
	InternalPort  int    `json:"internal_port"`
	InternalIP    string `json:"internal_ip"`
	Enabled       bool   `json:"enabled"`
	LeaseDuration int    `json:"lease_duration"` // seconds, 0 means permanent
	Source        string `json:"source"`         // "upnp" | "manual"
	CreatedAt     int64  `json:"created_at"`
	UpdatedAt     int64  `json:"updated_at"`
}

// Client is the IGD control interface. Implementations will be added in
// Phase 1 once Phase 0 confirms the modem's capabilities.
type Client interface {
	List(ctx context.Context) ([]PortMapping, error)
	Add(ctx context.Context, m PortMapping) error
	Delete(ctx context.Context, externalPort int, protocol string) error
	ExternalIP(ctx context.Context) (string, error)
}
