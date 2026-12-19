package trampoline

import (
	"fmt"
	"syscall"
)

// writeCode makes the page(s) read+write+execute, copies b in, and sets them
// back to read+execute, with the world stopped (see stw_linux.go). Linux
// allows RWX mappings unless a security module forbids it. Nothing between
// stopping and starting the world allocates or enters the scheduler: only raw
// syscalls, stores and the goroutine check (see quiesce.go) when check is set.
func writeCode(addr uintptr, b []byte, check bool) (string, error) {
	page := uintptr(syscall.Getpagesize())
	start := addr &^ (page - 1)
	size := ((addr + uintptr(len(b)) + page - 1) &^ (page - 1)) - start

	var e1, e2 syscall.Errno
	err := retry(func() bool {
		w := stopTheWorld(0)
		if check && busyIn(addr, len(b)) {
			startTheWorld(w)
			return false
		}
		_, _, e1 = syscall.RawSyscall(syscall.SYS_MPROTECT, start, size, syscall.PROT_READ|syscall.PROT_WRITE|syscall.PROT_EXEC)
		if e1 == 0 {
			storeCode(addr, b)
			_, _, e2 = syscall.RawSyscall(syscall.SYS_MPROTECT, start, size, syscall.PROT_READ|syscall.PROT_EXEC)
			flushICache(addr, len(b))
			syncCores()
		}
		startTheWorld(w)
		return true
	})
	if err != nil {
		return "", err
	}
	if e1 != 0 {
		return "", fmt.Errorf("trampoline: mprotect rwx: %w", e1)
	}
	mode := "linux stop-the-world, mprotect rwx then rx"
	if e2 != 0 {
		// The jump is in place; only the page stays writable.
		mode += fmt.Sprintf(" (page left writable: %v)", e2)
	}
	return mode, nil
}
