//go:build windows

package grpc

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func lockRunnerFile(file *os.File) (func() error, error) {
	return lockRunnerFileMode(file, false)
}

func lockRunnerFileMode(file *os.File, shared bool) (func() error, error) {
	// A byte beyond any practical SQLite file, separate from its locking bytes
	// at 0x40000000. Locking past EOF does not grow or alter the database.
	overlapped := &windows.Overlapped{Offset: 0xffffffff, OffsetHigh: 0x7fffffff}
	flags := uint32(windows.LOCKFILE_FAIL_IMMEDIATELY)
	if !shared {
		flags |= windows.LOCKFILE_EXCLUSIVE_LOCK
	}
	err := windows.LockFileEx(windows.Handle(file.Fd()), flags, 0, 1, 0, overlapped)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING) {
		return nil, errRunnerFileLocked
	}
	if err != nil {
		return nil, err
	}
	return func() error {
		return windows.UnlockFileEx(windows.Handle(file.Fd()), 0, 1, 0, overlapped)
	}, nil
}
