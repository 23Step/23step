//go:build windows

package reconcile

import "os"

func localPidAlive(pid int) bool {
	return false
}

type fileLock struct {
	path string
	f    *os.File
}

func tryAcquireLock(path string) (*fileLock, bool, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		if os.IsExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return &fileLock{path: path, f: f}, true, nil
}

func (l *fileLock) Release() {
	if l == nil {
		return
	}
	if l.f != nil {
		_ = l.f.Close()
		l.f = nil
	}
	if l.path != "" {
		_ = os.Remove(l.path)
	}
}
