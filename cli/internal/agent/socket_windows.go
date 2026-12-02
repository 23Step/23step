//go:build windows

package agent

import (
	"net"
	"os"
	"strings"
)

func socketFallbackDir() string {
	return os.TempDir()
}

func socketUserTag() string {
	u := strings.TrimSpace(os.Getenv("USERNAME"))
	if u == "" {
		return "user"
	}
	var b strings.Builder
	for _, r := range u {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "user"
	}
	return b.String()
}

func listenUnixPrivate(path string) (*net.UnixListener, error) {
	return net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
}

func sameUser(_ *net.UnixConn) bool {
	return true
}
