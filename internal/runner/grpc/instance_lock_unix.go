//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly || solaris

package grpc

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func lockRunnerFile(file *os.File) (func() error, error) {
	return lockRunnerFileMode(file, false)
}

func lockRunnerFileMode(file *os.File, shared bool) (func() error, error) {
	mode := unix.LOCK_EX
	if shared {
		mode = unix.LOCK_SH
	}
	if err := unix.Flock(int(file.Fd()), mode|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, errRunnerFileLocked
		}
		return nil, err
	}
	return func() error { return unix.Flock(int(file.Fd()), unix.LOCK_UN) }, nil
}
