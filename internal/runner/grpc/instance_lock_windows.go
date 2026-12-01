//go:build windows

package grpc

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func lockRunnerFile(file *os.File) (func() error, error) {
	// A byte beyond any practical SQLite file, separate from its locking bytes
	// at 0x40000000. Locking past EOF does not grow or alter the database.
	overlapped := &windows.Overlapped{Offset: 0xffffffff, OffsetHigh: 0x7fffffff}
	err := windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, overlapped)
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
