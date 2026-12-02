//go:build !linux && !darwin && !freebsd

package pathguard

import (
	"errors"
	"os"
	"strings"
)

func isRootEscapeError(err error) bool {
	// os.Root currently wraps its unexported errPathEscapes sentinel in a
	// PathError, so errors.Is cannot identify it on these platforms either.
	return strings.HasSuffix(err.Error(), "path escapes from parent")
}

func isRootNotDirectoryError(err error) bool {
	var pathErr *os.PathError
	return errors.As(err, &pathErr) && pathErr.Err != nil && pathErr.Err.Error() == "not a directory"
}
