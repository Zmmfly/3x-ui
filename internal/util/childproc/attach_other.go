//go:build !windows

package childproc

import "os/exec"

// Attach ties the child to the panel's lifetime when the platform supports a job object.
func Attach(_ *exec.Cmd) {}
