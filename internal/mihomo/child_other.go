//go:build !linux

package mihomo

import "os/exec"

func prepareChild(_ *exec.Cmd) {}
