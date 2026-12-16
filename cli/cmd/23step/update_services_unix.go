//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

const supportsServeExecReload = true

func registerServeReloadSignal() (<-chan os.Signal, func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGUSR2)
	return ch, func() {
		signal.Stop(ch)
	}
}

func signalReloadProcess(pid int) error {
	if pid <= 1 {
		return errors.New("invalid pid")
	}
	return syscall.Kill(pid, syscall.SIGUSR2)
}

func execReplaceSelf(binPath string, argv []string) error {
	return syscall.Exec(binPath, argv, os.Environ())
}

func processAlive(pid int) bool {
	if pid <= 1 {
		return false
	}
	err := syscall.Kill(pid, 0)
	if err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	// Treat zombie processes as exited: the process has already terminated and
	// is only waiting to be reaped by its parent.
	return !isZombieProcess(pid)
}

func isZombieProcess(pid int) bool {
	if runtime.GOOS == "linux" {
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return true
		}
		s := string(b)
		i := strings.LastIndex(s, ")")
		if i < 0 || i+2 >= len(s) {
			return false
		}
		fields := strings.Fields(s[i+2:])
		return len(fields) > 0 && fields[0] == "Z"
	}
	out, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return true
	}
	st := strings.TrimSpace(string(out))
	return st == "" || strings.HasPrefix(st, "Z")
}

func terminateProcess(pid int) error {
	if pid <= 1 {
		return errors.New("invalid pid")
	}
	err := syscall.Kill(pid, syscall.SIGTERM)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func detachServiceCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func listUserStep23Processes() []runningService {
	uid := strconv.Itoa(os.Getuid())
	out, err := exec.Command("ps", "-u", uid, "-o", "pid=,ppid=,stat=,args=").Output()
	if err != nil {
		return nil
	}
	return parseProcessTable(string(out), os.Getpid())
}
