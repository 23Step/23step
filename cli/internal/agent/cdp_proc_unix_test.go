//go:build !windows

package agent

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

func configureChromeCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killChromeCmd(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_, _ = cmd.Process.Wait()
	}
}

func chromeExited(cmd *exec.Cmd) bool {
	return cmd.Process == nil || cmd.Process.Signal(syscall.Signal(0)) != nil
}

func displayBusy(n int) bool {
	sock := fmt.Sprintf("/tmp/.X11-unix/X%d", n)
	lock := fmt.Sprintf("/tmp/.X%d-lock", n)
	b, err := os.ReadFile(lock)
	if err != nil {
		if _, statErr := os.Stat(sock); statErr == nil {
			return true
		}
		return false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || syscall.Kill(pid, 0) == nil {
		return true
	}
	_ = os.Remove(sock)
	_ = os.Remove(lock)
	return false
}
