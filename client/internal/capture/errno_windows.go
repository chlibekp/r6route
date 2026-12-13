//go:build windows

package capture

import "syscall"

func errorsErrno(n uintptr) error { return syscall.Errno(n) }
