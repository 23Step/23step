//go:build windows

package launcher

import "os/exec"

func configureDetachedProcess(cmd *exec.Cmd) {
	_ = cmd
}
