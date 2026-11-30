//go:build linux

package agent

import (
	"net"
	"os"
	"syscall"
)

func sameUser(conn *net.UnixConn) bool {
	raw, err := conn.SyscallConn()
	if err != nil {
		return false
	}
	var cred *syscall.Ucred
	var getErr error
	if err := raw.Control(func(fd uintptr) {
		cred, getErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || getErr != nil || cred == nil {
		return false
	}
	return cred.Uid == uint32(os.Getuid())
}
