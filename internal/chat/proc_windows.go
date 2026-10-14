//go:build windows

package chat

import "os/exec"

// Windows has no process groups in the POSIX sense here; killing the process is the best
// we do without extra job-object plumbing.
func newProcessGroup(cmd *exec.Cmd) {}

func killProcessTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
}
