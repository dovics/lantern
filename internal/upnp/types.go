package upnp

import (
	"net"
	"strings"
	"time"
)

const (
	// CapacityEstimate is the home Huawei modem's mapping-table capacity,
	// inferred in Phase 0 (5 existing + 59 added = 64, then code 500).
	CapacityEstimate = 64
	// MaxEnumeration is the safety cap for GetGenericPortMappingEntry loops
	// (stops even if a buggy device never returns 713).
	MaxEnumeration = 256

	// DescriptionPrefix marks router mappings created by LANtern. Full router
	// description = "lantern: <name>" (or "lantern" when no name is given).
	DescriptionPrefix = "lantern: "
	// DescriptionMarker is the bare marker accepted as an owned description.
	DescriptionMarker = "lantern"
	// MaxDescriptionLen bounds the description written to the router.
	MaxDescriptionLen = 64

	// SourceLantern and SourceUPnP are the values of PortMapping.Source.
	// "manual" from the Phase 1 skeleton is no longer emitted.
	SourceLantern = "lantern" // owned by LANtern (created or adopted)
	SourceUPnP    = "upnp"    // discovered on the router, not owned by LANtern

	// Settings keys for the persisted public-IP baseline.
	SettingPublicIP      = "public_ip.current"
	SettingPublicIPSince = "public_ip.since"

	// Default times.
	DefaultReconcileInterval = 60 * time.Second
	DefaultPublicIPInterval  = 60 * time.Second
	DefaultDiscoverTimeout   = 5 * time.Second
	DefaultSOAPTimeout       = 5 * time.Second
	MaxBackoff               = 5 * time.Minute
	LeaseRenewMinPeriod      = 5 * time.Minute
	NotifyCooldown           = 10 * time.Minute
)

// RouterMapping is one entry reported by the router's IGD (or to be written
// to it). RemoteHost is always "" (wildcard) on the home modem.
type RouterMapping struct {
	Protocol      string `json:"protocol"`
	ExternalPort  int    `json:"external_port"`
	InternalPort  int    `json:"internal_port"`
	InternalIP    string `json:"internal_ip"`
	Description   string `json:"description"`
	Enabled       bool   `json:"enabled"`
	LeaseDuration int    `json:"lease_duration"`
}

// Key returns the router's uniqueness key "PROTOCOL/externalPort".
func (m RouterMapping) Key() string { return MappingKey(m.Protocol, m.ExternalPort) }

// MappingKey builds the (protocol, external_port) key.
func MappingKey(protocol string, externalPort int) string {
	return strings.ToUpper(protocol) + "/" + itoa(externalPort)
}

// PortMapping is the API representation of one mapping: router entries merged
// with LANtern's ledger. Its fields are a superset of the Phase 1 skeleton
// PortMapping (id, device_id, name, protocol, external_port, internal_port,
// internal_ip, enabled, lease_duration, source, created_at, updated_at) plus
// owned and lease_remaining.
type PortMapping struct {
	ID             int64  `json:"id"` // >0: ledger id (owned); <0: deterministic synthesized id (non-owned)
	DeviceID       *int64 `json:"device_id,omitempty"`
	Name           string `json:"name"` // router description (owned mappings carry the "lantern: " prefix)
	Protocol       string `json:"protocol"`
	ExternalPort   int    `json:"external_port"`
	InternalPort   int    `json:"internal_port"`
	InternalIP     string `json:"internal_ip"`
	Enabled        bool   `json:"enabled"`
	LeaseDuration  int    `json:"lease_duration"`
	Source         string `json:"source"` // "lantern" (owned) | "upnp" (not owned)
	CreatedAt      int64  `json:"created_at"`
	UpdatedAt      int64  `json:"updated_at"`
	Owned          bool   `json:"owned"`
	LeaseRemaining *int64 `json:"lease_remaining,omitempty"` // seconds left for leased owned mappings
	Description    string `json:"description,omitempty"`     // raw router description (name is the display name)
	Owner          string `json:"owner,omitempty"`           // "router" (discovered on router) | "ledger" (owned, currently absent)
	Present        bool   `json:"present"`                   // true when currently present on the router
	Deletable      bool   `json:"deletable"`                 // internal_ip belongs to this host: the router is expected to accept DeletePortMapping for it
}

// LocalIPv4s returns the non-loopback, non-link-local unicast IPv4 addresses
// of the local interfaces (LAN, tailscale0, docker bridges, ...). It is used
// as the default set for PortMapping.Deletable.
func LocalIPv4s() []string {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	out := make([]string, 0, len(addrs))
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		v4 := ip.To4()
		if v4 == nil || v4.IsLoopback() || v4.IsUnspecified() || v4.IsLinkLocalUnicast() {
			continue
		}
		s := v4.String()
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// normalizeIPv4 returns the canonical dotted-quad form of an IPv4 address
// string, or "" when s is not a valid IPv4 address.
func normalizeIPv4(s string) string {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil {
		return ""
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ""
}

// RouterStatus summarizes the UPnP IGD link and mapping table.
type RouterStatus struct {
	Available      bool   `json:"available"`
	Capacity       int    `json:"capacity"` // estimated 64
	Used           int    `json:"used"`
	ControlURL     string `json:"control_url,omitempty"`
	Name           string `json:"name,omitempty"` // IGD friendlyName
	UDN            string `json:"udn,omitempty"`
	LastSyncAt     int64  `json:"last_sync_at,omitempty"`
	LastError      string `json:"last_error,omitempty"`
	Degraded       bool   `json:"degraded,omitempty"` // table full / write failures: read-only + keep-alive only
	DegradedReason string `json:"degraded_reason,omitempty"`
	// LocalIP is the preferred LAN IPv4 of this host (the SOAP source
	// address); the only internal target the home Huawei modem accepts.
	LocalIP string `json:"local_ip"`
	// LocalIPs lists every local IPv4 used for Deletable/target checks.
	LocalIPs []string `json:"local_ips"`
	// OnlyLocalTargets reports whether the router rejects mappings whose
	// internal client is not this host (Huawei: UPnP 402 Invalid Args).
	OnlyLocalTargets bool `json:"only_local_targets"`
}

// ListResponse is the body of GET /api/port-mappings, POST /api/port-mappings/sync
// and GET /api/upnp/status (mappings subset).
type ListResponse struct {
	Mappings []PortMapping `json:"mappings"`
	Count    int           `json:"count"`
	Router   RouterStatus  `json:"router"`
}

// DeviceInfo describes the discovered IGD.
type DeviceInfo struct {
	Location     string    `json:"location,omitempty"`
	ControlURL   string    `json:"control_url,omitempty"`
	UDN          string    `json:"udn,omitempty"`
	FriendlyName string    `json:"friendly_name,omitempty"`
	Manufacturer string    `json:"manufacturer,omitempty"`
	ModelName    string    `json:"model_name,omitempty"`
	DiscoveredAt time.Time `json:"discovered_at,omitempty"`
}

// SystemStatus is exposed at /api/system under "upnp" and at GET /api/upnp/status.
type SystemStatus struct {
	Available         bool   `json:"available"`
	Reason            string `json:"reason,omitempty"`
	ControlURL        string `json:"control_url,omitempty"`
	CapacityEstimate  int    `json:"capacity_estimate"`
	Used              int    `json:"used"`
	LastSyncAt        int64  `json:"last_sync_at,omitempty"`
	LastError         string `json:"last_error,omitempty"`
	PublicIP          string `json:"public_ip,omitempty"`
	PublicIPSince     int64  `json:"public_ip_since,omitempty"`
	PublicIPCheckedAt int64  `json:"public_ip_checked_at,omitempty"`
	PublicIPOK        bool   `json:"public_ip_ok"`
	PublicIPError     string `json:"public_ip_error,omitempty"`
	OwnedCount        int    `json:"owned_count"`
	Degraded          bool   `json:"degraded,omitempty"`
	DegradedReason    string `json:"degraded_reason,omitempty"`
	ReconcileInterval int    `json:"reconcile_interval_sec"`
	PublicIPInterval  int    `json:"public_ip_interval_sec"` // 0 = disabled
	LastRebuildCount  int    `json:"last_rebuild_count,omitempty"`
	LastRebuildAt     int64  `json:"last_rebuild_at,omitempty"`
	// LocalIP is the preferred LAN IPv4 of this host (same as
	// RouterStatus.LocalIP); the only internal target the home Huawei modem
	// accepts.
	LocalIP string `json:"local_ip,omitempty"`
}

// CreateRequest is the validated POST /api/port-mappings body.
type CreateRequest struct {
	DeviceID      *int64 `json:"device_id"`
	Name          string `json:"name"`
	Protocol      string `json:"protocol"`
	ExternalPort  int    `json:"external_port"`
	InternalPort  int    `json:"internal_port"`
	InternalIP    string `json:"internal_ip"`
	LeaseDuration int    `json:"lease_duration"`
	Overwrite     bool   `json:"overwrite"`
}

// DeleteRequest selects a mapping to delete. Either ID (from GET; positive
// ledger id or negative synthesized id) or Protocol+ExternalPort (query
// parameters) is used. Force is required for mappings not owned by LANtern.
type DeleteRequest struct {
	ID           int64
	Protocol     string
	ExternalPort int
	Force        bool
}

// OwnedDescription builds the router description for an owned mapping:
// "lantern: <name>" (or "lantern"). It never double-prefixes a name that
// already starts with "lantern". The result is capped at MaxDescriptionLen.
func OwnedDescription(name string) string {
	name = strings.TrimSpace(name)
	if name == DescriptionMarker {
		name = ""
	} else if rest, ok := strings.CutPrefix(name, DescriptionPrefix); ok {
		name = strings.TrimSpace(rest)
	}
	desc := DescriptionMarker
	if name != "" {
		desc = DescriptionPrefix + name
	}
	return truncateBytes(desc, MaxDescriptionLen)
}

// HasOwnedDescription reports whether desc carries LANtern's ownership marker.
func HasOwnedDescription(desc string) bool {
	desc = strings.TrimSpace(desc)
	return desc == DescriptionMarker || strings.HasPrefix(desc, DescriptionPrefix)
}

// DisplayName strips LANtern's ownership prefix from a description.
func DisplayName(desc string) string {
	desc = strings.TrimSpace(desc)
	if desc == DescriptionMarker {
		return ""
	}
	if strings.HasPrefix(desc, DescriptionPrefix) {
		return strings.TrimSpace(strings.TrimPrefix(desc, DescriptionPrefix))
	}
	return desc
}

// LedgerMatches reports whether a router mapping matches a ledger row on
// (protocol, external_port, internal_ip, internal_port). Description is not
// part of the match: the ledger key plus target identify the mapping.
func LedgerMatches(m RouterMapping, o OwnedLedgerRow) bool {
	return strings.EqualFold(m.Protocol, o.Protocol) &&
		m.ExternalPort == o.ExternalPort &&
		m.InternalIP == o.InternalIP &&
		m.InternalPort == o.InternalPort
}

// OwnedLedgerRow is the minimal ledger view needed by the pure helpers (kept
// separate from store.OwnedMapping so tests do not need the store).
type OwnedLedgerRow struct {
	ID            int64
	DeviceID      *int64
	Protocol      string
	ExternalPort  int
	InternalPort  int
	InternalIP    string
	Description   string
	LeaseDuration int
	Enabled       bool
	LastAppliedAt int64
	CreatedAt     int64
	UpdatedAt     int64
}

// IsOwnedRouterMapping reports whether a router entry is owned by LANtern
// given the ledger row at the same key (if any): either the ledger row matches
// the mapping, or the description carries the "lantern" prefix.
func IsOwnedRouterMapping(m RouterMapping, row *OwnedLedgerRow) bool {
	if row != nil && LedgerMatches(m, *row) {
		return true
	}
	return HasOwnedDescription(m.Description)
}

// nonOwnedIDBase separates synthesized negative ids from ledger ids (which
// are positive autoincrement values).
const nonOwnedIDBase = 1_000_000_000

// NonOwnedID returns the deterministic decodable negative id synthesized for
// a mapping LANtern does not own. Encoding: -(base + externalPort*2 + protoBit)
// where protoBit is 0 for TCP and 1 for UDP. It is stable across list calls as
// long as the mapping exists, and DecodeNonOwnedID recovers the router key so
// DELETE /api/port-mappings/{id}?force=true works without extra query params.
func NonOwnedID(protocol string, externalPort int) int64 {
	bit := int64(0)
	if strings.EqualFold(protocol, "UDP") {
		bit = 1
	}
	return -(nonOwnedIDBase + int64(externalPort)*2 + bit)
}

// DecodeNonOwnedID recovers (protocol, externalPort) from a synthesized
// negative id. ok is false when id is not a valid synthesized id.
func DecodeNonOwnedID(id int64) (protocol string, externalPort int, ok bool) {
	if id > -nonOwnedIDBase {
		return "", 0, false
	}
	v := -id - nonOwnedIDBase
	bit := v & 1
	port := int(v >> 1)
	if port < 1 || port > 65535 {
		return "", 0, false
	}
	if bit == 1 {
		return "UDP", port, true
	}
	return "TCP", port, true
}

// LeaseRemaining returns the seconds left on a leased owned mapping given the
// last time it was applied to the router, or nil for permanent mappings.
func LeaseRemaining(lease int64, lastAppliedAt, now int64) *int64 {
	if lease <= 0 || lastAppliedAt <= 0 {
		return nil
	}
	left := lease - (now - lastAppliedAt)
	if left < 0 {
		left = 0
	}
	return &left
}

func truncateBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	b := []byte(s[:max])
	// Do not cut in the middle of a UTF-8 rune.
	for len(b) > 0 && b[len(b)-1]&0xC0 == 0x80 {
		b = b[:len(b)-1]
	}
	if len(b) > 0 && b[len(b)-1] >= 0xC0 {
		b = b[:len(b)-1]
	}
	return strings.TrimRight(string(b), " ")
}

func itoa(n int) string { return strings.TrimSpace(formatInt(n)) }

func formatInt(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [24]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
