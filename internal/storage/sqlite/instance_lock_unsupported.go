//go:build !linux && !darwin && !windows

package sqlite

import (
	"errors"
	"os"
)

func lockInstanceFile(*os.File) (func() error, error) {
	return nil, errors.New("Council database instance locking is unsupported on this platform")
}
