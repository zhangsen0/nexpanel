//go:build unix

package database

import (
	"os/exec"
	"syscall"
	"time"
)

// configureCommand runs the client in its own process group and kills the
// whole group when the timeout/cancellation fires. This prevents a client's
// children from keeping the output pipes open after the direct child is gone.
func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err == nil || err == syscall.ESRCH {
			return nil
		}
		return cmd.Process.Kill()
	}
}
