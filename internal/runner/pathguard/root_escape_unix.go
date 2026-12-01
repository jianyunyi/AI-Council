//go:build linux || darwin || freebsd

package pathguard

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

func isRootEscapeError(err error) bool {
	// os.Root currently wraps its unexported errPathEscapes sentinel in a
	// PathError, so errors.Is cannot identify that case. Keep the suffix exact
	// to avoid treating unrelated filesystem failures as path-policy rejects.
	return errors.Is(err, unix.EXDEV) || strings.HasSuffix(err.Error(), "path escapes from parent")
}

func isRootNotDirectoryError(err error) bool {
	if errors.Is(err, unix.ENOTDIR) {
		return true
	}
	var pathErr *os.PathError
	return errors.As(err, &pathErr) && pathErr.Err != nil && pathErr.Err.Error() == "not a directory"
}
