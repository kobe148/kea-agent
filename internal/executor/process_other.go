//go:build !linux && !darwin

package executor

import "os/exec"

// Fail closed until the host supports equivalent process-group cancellation.
const supported = false

func isolateGroup(*exec.Cmd) {}
