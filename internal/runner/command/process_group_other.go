//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !solaris

package command

import "os/exec"

// These platforms retain exec.CommandContext's direct-process cancellation.
// WaitDelay still bounds inherited-output-pipe waits, but process-tree
// termination requires a native job/supervisor implementation.
func configureProcessGroup(*exec.Cmd) {}

func cleanupProcessGroup(*exec.Cmd) error { return nil }
