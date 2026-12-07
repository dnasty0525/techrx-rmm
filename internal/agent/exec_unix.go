//go:build !windows

package agent

import (
	"os/exec"
	"syscall"
)

func setProcAttrs(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	// negative pid = whole process group
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

func reboot() {
	exec.Command("/sbin/shutdown", "-r", "now").Run()
}
