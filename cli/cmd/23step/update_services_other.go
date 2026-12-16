//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
)

const supportsServeExecReload = false

func registerServeReloadSignal() (<-chan os.Signal, func()) {
	return nil, func() {}
}

func signalReloadProcess(pid int) error {
	return errors.New("in-place reload not supported on windows")
}

func execReplaceSelf(binPath string, argv []string) error {
	return errors.New("in-place reload not supported on windows")
}

func processAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	return err == nil && p != nil
}

func terminateProcess(pid int) error {
	p, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return p.Kill()
}

func detachServiceCmd(cmd *exec.Cmd) {}

func listUserStep23Processes() []runningService {
	return nil
}
