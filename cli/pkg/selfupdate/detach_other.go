//go:build !darwin && !linux

package selfupdate

import "os/exec"

func configureDetached(_ *exec.Cmd) {}
