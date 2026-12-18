//go:build linux

package mmap

import "syscall"

// replacePool maps fresh read-write-execute anonymous memory over the pool's
// BSS pages. Only codePool lives there, so MAP_FIXED replaces nothing else.
func replacePool(base, size uintptr) error {
	got, _, errno := syscall.Syscall6(syscall.SYS_MMAP, base, size,
		syscall.PROT_READ|syscall.PROT_WRITE|syscall.PROT_EXEC,
		syscall.MAP_PRIVATE|syscall.MAP_ANON|syscall.MAP_FIXED, ^uintptr(0), 0)
	if errno != 0 {
		return errno
	}
	if got != base {
		return syscall.EINVAL
	}
	return nil
}
