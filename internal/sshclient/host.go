// Package sshclient implements LANtern's embedded SSH/SFTP client: host
// resolution and device address following, credential parsing, TOFU host key
// verification, shell sessions and SFTP file operations, plus the background
// device-to-device transfer manager.
package sshclient

import (
	"net"
	"strings"

	"github.com/dovics/lantern/internal/scanner"
)

// ResolvedHost returns the device's current usable address ("" when nil or
// unknown): the primary IP when present, otherwise for tailnet devices the
// host part of CurAddr or the MagicDNS name.
func ResolvedHost(dev *scanner.Device) string {
	if dev == nil {
		return ""
	}
	if ip := strings.TrimSpace(dev.IP); ip != "" {
		return ip
	}
	if dev.Network == scanner.NetworkTailnet {
		if addr := strings.TrimSpace(dev.CurAddr); addr != "" {
			if host, _, err := net.SplitHostPort(addr); err == nil {
				if host = strings.TrimSpace(host); host != "" {
					return host
				}
			} else if !strings.Contains(addr, ":") || net.ParseIP(addr) != nil {
				// Bare host/IP without a port.
				return addr
			}
		}
		if dns := strings.TrimSpace(dev.TailnetDNSName); dns != "" {
			return dns
		}
	}
	return ""
}

// EffectiveHost resolves the address to dial for a connection. resolved is
// the current address of the associated device ("" when dev is nil). When the
// connection has a device association and the stored host is empty, the
// connection follows the device (effective = resolved); a non-empty host
// overrides it. Without a device, effective is host.
func EffectiveHost(host string, dev *scanner.Device) (resolved, effective string) {
	if dev == nil {
		return "", host
	}
	resolved = ResolvedHost(dev)
	if host == "" {
		return resolved, resolved
	}
	return resolved, host
}
