//go:build !linux

package metrics

// listIPv6Neighbors is a no-op on non-Linux platforms (no netlink).
func listIPv6Neighbors() ([]V6Neighbor, error) { return nil, nil }
