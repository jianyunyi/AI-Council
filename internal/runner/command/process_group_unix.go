//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly || solaris

package command

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return terminateProcessGroup(cmd.Process)
	}
}

func cleanupProcessGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := terminateProcessGroup(cmd.Process)
	if errors.Is(err, os.ErrProcessDone) {
		return nil
	}
	return err
}

func terminateProcessGroup(process *os.Process) error {
	groupErr := syscall.Kill(-process.Pid, syscall.SIGKILL)
	if groupErr == nil {
		return nil
	}
	// A command may have already exited (or deliberately changed its process
	procErr := process.Kill()
	if errors.Is(groupErr, syscall.ESRCH) {
		if procErr == nil {
			return nil
		}
		if errors.Is(procErr, os.ErrProcessDone) {
			return os.ErrProcessDone
		}
		return procErr
	}
	if procErr != nil {
		return errors.Join(groupErr, procErr)
	}
	return groupErr
}
