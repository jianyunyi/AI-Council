//go:build linux || darwin || freebsd

package pathguard

import "syscall"

const nonblockFlag = syscall.O_NONBLOCK
