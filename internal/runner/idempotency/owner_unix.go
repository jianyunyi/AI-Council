//go:build !windows

package idempotency

import (
	"os"

	"golang.org/x/sys/unix"
)

func lockOwner(file *os.File) error {
	return unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB)
}

func databaseLinkCount(path string) (uint64, error) {
	var info unix.Stat_t
	if err := unix.Stat(path, &info); err != nil {
		return 0, err
	}
	return uint64(info.Nlink), nil
}
