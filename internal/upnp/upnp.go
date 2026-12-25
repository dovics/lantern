// Package upnp wraps the UPnP IGD control channel used to enumerate and
// manage port mappings on the home router (a Huawei optical modem whose only
// reliable control interface is UPnP), plus the Service that keeps LANtern's
// owned mappings alive, rebuilds them after loss, and monitors the public IP.
//
// Phase 0 findings that shape this package:
//   - the modem exposes only WANIPConnection:1 (no WANPPPConnection, no IGD:2);
//   - the control URL port changes on rediscovery, so it is never hard-coded
//     and any transport failure triggers a fresh SSDP discovery;
//   - SSDP returns a decoy responder (192.168.1.17, description 403) which is
//     skipped by validating that the device description loads and contains
//     WANIPConnection:1;
//   - GetPortMappingNumberOfEntries / GetPortMappingEnabled are unsupported
//     (401); enumeration walks GetGenericPortMappingEntry(0..) until 713 with
//     a safety cap;
//   - the mapping table holds ~64 entries and AddPortMapping returns
//     "500 Internal Server Error" when full (not 718/728);
//   - AddPortMapping silently overwrites an entry with the same
//     (external_port, protocol), so a pre-check is mandatory.
package upnp

import "context"

// IGD is the abstract control channel used by the Service. GoupnpIGD is the
// real implementation; FakeIGD is the in-memory implementation used in
// tests/API tests.
type IGD interface {
	// Discover locates the IGD (SSDP + description validation) and prepares
	// the control channel. It must be called before any other operation.
	Discover(ctx context.Context) (DeviceInfo, error)
	// Info returns the currently discovered device (zero value if none).
	Info() DeviceInfo
	// List enumerates every mapping on the router (GetGenericPortMappingEntry
	// until 713, capped at MaxEnumeration).
	List(ctx context.Context) ([]RouterMapping, error)
	// GetSpecific looks up one mapping by (protocol, external_port). A missing
	// entry is reported as a *UPnPError with code 714 (see IsNoSuchEntry).
	GetSpecific(ctx context.Context, protocol string, externalPort int) (RouterMapping, error)
	// Add writes a mapping with AddPortMapping. The router silently overwrites
	// an existing entry with the same (protocol, external_port).
	Add(ctx context.Context, m RouterMapping) error
	// Delete removes a mapping with DeletePortMapping. A missing entry is
	// reported as a *UPnPError with code 714.
	Delete(ctx context.Context, protocol string, externalPort int) error
	// ExternalIP calls GetExternalIPAddress.
	ExternalIP(ctx context.Context) (string, error)
}
