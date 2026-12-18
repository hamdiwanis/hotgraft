//go:build linux

package mmap

import "syscall"

const mapFixedNoReplace = 0x100000 // MAP_FIXED_NOREPLACE, Linux 4.17+

// allocFixed maps anonymous memory exactly at addr, or fails without touching
// existing mappings. Kernels before 4.17 ignore MAP_FIXED_NOREPLACE and treat
// addr as a hint, so the result is checked too.
func allocFixed(addr, size uintptr, prot int) error {
	got, _, errno := syscall.Syscall6(syscall.SYS_MMAP, addr, size, uintptr(prot),
		syscall.MAP_PRIVATE|syscall.MAP_ANON|mapFixedNoReplace, ^uintptr(0), 0)
	if errno != 0 {
		return errno
	}
	if got != addr {
		syscall.Syscall(syscall.SYS_MUNMAP, got, size, 0)
		return syscall.EEXIST
	}
	return nil
}
