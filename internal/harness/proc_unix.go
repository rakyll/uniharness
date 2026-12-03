//go:build unix

package harness

import (
	"os/exec"
	"syscall"
)

// setProcessGroup puts the harness in its own process group so that any
// tools it spawns are interrupted together with it.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func interruptProcess(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	// Negative pid signals the whole process group.
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
}
