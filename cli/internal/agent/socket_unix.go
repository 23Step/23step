//go:build !windows

package agent

import (
	"fmt"
	"net"
	"os"
	"syscall"
)

func socketFallbackDir() string {
	return "/tmp"
}

func socketUserTag() string {
	return fmt.Sprintf("%d", os.Getuid())
}

func listenUnixPrivate(path string) (*net.UnixListener, error) {
	old := syscall.Umask(0o077)
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	syscall.Umask(old)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}
