//go:build !unix

package database

import (
	"os/exec"
	"time"
)

// configureCommand limits how long Wait keeps waiting for output pipes after
// the process exited or was cancelled. Platforms without process groups rely
// on CommandContext's default kill.
func configureCommand(cmd *exec.Cmd) {
	cmd.WaitDelay = 2 * time.Second
}
