//go:build !linux && !darwin && !windows

package agent

import "net"

func sameUser(_ *net.UnixConn) bool {
	return false
}
