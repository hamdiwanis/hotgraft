package trampoline

import (
	"fmt"
	"syscall"
)

// writeCode makes the page(s) read+write+execute, copies b in, and sets them
// back to read+execute, with the world stopped (see stw_linux.go). Linux
// allows RWX mappings unless a security module forbids it. Nothing between
// stopping and starting the world allocates or enters the scheduler: only raw
// syscalls and stores.
func writeCode(addr uintptr, b []byte) (string, error) {
	page := uintptr(syscall.Getpagesize())
	start := addr &^ (page - 1)
	size := ((addr + uintptr(len(b)) + page - 1) &^ (page - 1)) - start

	w := stopTheWorld(0)
	_, _, e1 := syscall.RawSyscall(syscall.SYS_MPROTECT, start, size, syscall.PROT_READ|syscall.PROT_WRITE|syscall.PROT_EXEC)
	var e2 syscall.Errno
	if e1 == 0 {
		storeCode(addr, b)
		_, _, e2 = syscall.RawSyscall(syscall.SYS_MPROTECT, start, size, syscall.PROT_READ|syscall.PROT_EXEC)
		flushICache(addr, len(b))
		syncCores()
	}
	startTheWorld(w)

	if e1 != 0 {
		return "", fmt.Errorf("trampoline: mprotect rwx: %w", e1)
	}
	if e2 != 0 {
		return "", fmt.Errorf("trampoline: mprotect rx: %w", e2)
	}
	return "linux stop-the-world, mprotect rwx then rx", nil
}
