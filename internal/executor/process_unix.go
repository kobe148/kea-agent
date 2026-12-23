//go:build linux || darwin

package executor

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

const supported = true

// The agent owns its process group. Timeout targets the whole group, never
// the parent service. This cannot contain code that deliberately detaches.
// Only operator-trusted CLIs are allowed on this host backend.
func isolateGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
