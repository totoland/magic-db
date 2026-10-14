//go:build !windows

package chat

import (
	"os/exec"
	"syscall"
)

// newProcessGroup puts the child in its own process group so the whole tree can be killed.
// kiro-cli spawns a Node agent server; killing only the parent leaves that child holding
// the stdout pipe open, which would make the turn hang until the grandchild exits.
func newProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcessTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	if pgid, err := syscall.Getpgid(cmd.Process.Pid); err == nil && pgid == cmd.Process.Pid {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		return
	}
	_ = cmd.Process.Kill()
}
