//go:build windows

package winaudio

import "syscall"

func syscallN(fn uintptr, args ...uintptr) (uintptr, uintptr, syscall.Errno) {
	return syscall.SyscallN(fn, args...)
}
