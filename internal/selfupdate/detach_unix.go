//go:build linux || darwin

package selfupdate

import (
	"os/exec"
	"syscall"
)

// detach starts cmd in a session of its own, so launchd stopping the job's
// process group leaves it running.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
