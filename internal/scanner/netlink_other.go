//go:build !linux

package scanner

import "errors"

func readNeighborsNetlink(string) ([]NeighborEntry, error) {
	return nil, errors.New("netlink unsupported on this platform")
}
