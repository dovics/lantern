//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package scanner

import "syscall"

func reusePortControl(network, address string, c syscall.RawConn) error { return nil }
