package trampoline

import (
	"fmt"
	"slices"
	"syscall"

	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
)

// writeCode makes the pages that ws are in read+write+execute, writes them, and
// sets the pages back to read+execute, with the world stopped (see
// stw_linux.go). Linux allows RWX mappings unless a security module forbids it,
// and the pages of loaded code are always mapped so (mmap/pool_linux.go).
// Nothing between stopping and starting the world allocates or enters the
// scheduler: only raw syscalls, stores and the goroutine check (see quiesce.go)
// when a guard lists PCs. After an error, done tells which were written.
func writeCode(ws []*write) (string, error) {
	ps := pagesOf(slices.DeleteFunc(slices.Clone(ws), func(w *write) bool { return mmap.InPool(w.addr) }),
		uintptr(syscall.Getpagesize()))
	protect := func(p pages, prot uintptr) syscall.Errno {
		_, _, e := syscall.RawSyscall(syscall.SYS_MPROTECT, p.start, p.size, prot)
		return e
	}
	const rx, rwx = syscall.PROT_READ | syscall.PROT_EXEC, syscall.PROT_READ | syscall.PROT_WRITE | syscall.PROT_EXEC

	var e1, e2 syscall.Errno
	err := whenQuiet(ws, func() bool {
		for i, p := range ps {
			if e1 = protect(p, rwx); e1 != 0 {
				for _, p := range ps[:i] {
					protect(p, rx)
				}
				return false
			}
		}
		for _, w := range ws {
			if w.ready() {
				storeCode(w.addr, w.b)
			}
		}
		for _, p := range ps {
			if e := protect(p, rx); e != 0 {
				e2 = e
			}
		}
		for _, w := range ws {
			if w.ready() {
				flushICache(w.addr, len(w.b))
				w.done = true
			}
		}
		syncCores()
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
		// The jumps are in place; only a page stays writable.
		mode += fmt.Sprintf(" (page left writable: %v)", e2)
	}
	return mode, nil
}
