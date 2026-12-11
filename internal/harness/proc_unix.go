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

// killProcessGroup SIGKILLs every process left in the harness' process group.
//
// It is called after the harness itself has been reaped. That is safe: while
// any member of the group is alive its id cannot be reused for another
// process, and if none is left the call fails with ESRCH.
func killProcessGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
