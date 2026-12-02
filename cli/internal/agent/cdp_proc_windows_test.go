//go:build windows

package agent

import "os/exec"

func configureChromeCmd(_ *exec.Cmd) {}

func killChromeCmd(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}
}

func chromeExited(cmd *exec.Cmd) bool {
	return cmd.Process == nil || processGone(cmd.Process.Pid)
}

func displayBusy(_ int) bool {
	return true
}
