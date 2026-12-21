//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly && !solaris

package grpc

import (
	"errors"
	"os"
)

func lockRunnerFile(*os.File) (func() error, error) {
	return lockRunnerFileMode(nil, false)
}

func lockRunnerFileMode(*os.File, bool) (func() error, error) {
	return nil, errors.New("Runner database instance locking is unsupported on this platform")
}
