package trampoline

import (
	"fmt"
	"syscall"
	"unsafe"
)

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procVirtualProtect        = kernel32.NewProc("VirtualProtect")
	procFlushInstructionCache = kernel32.NewProc("FlushInstructionCache")
	procGetCurrentProcess     = kernel32.NewProc("GetCurrentProcess")
)

const pageExecuteReadWrite = 0x40

// flush makes the code at addr visible to every core. Tests replace it.
var flush = func(addr uintptr, n int) {
	proc, _, _ := procGetCurrentProcess.Call()
	procFlushInstructionCache.Call(proc, addr, uintptr(n))
}

// writeCode makes the pages that ws are in writable (they stay executable),
// writes them with the world stopped, restores the old protection and flushes
// the instruction cache. After an error, done tells which were written.
//
// The protection changes happen outside the stop: Windows system calls go
// through the scheduler (entersyscall), which must not run while the world is
// stopped. Code on a read-write-execute page still runs normally, and only
// the stores themselves need the stop (see quiesce.go for what is checked
// first). Resuming goroutines after the stop goes through the kernel, which
// serializes each core before it runs the new bytes. On arm64 one B
// instruction may be swapped under a running core; a core that still has the
// old instruction cached until the flush runs the old function, which stays
// valid.
//
// That does not go for a thunk: as soon as a jump leads to it, an arm64 core may
// run it, and without a flush that is what the memory held before. So thunks are
// written and flushed first, which needs no stop: nothing leads to them yet.
func writeCode(ws []*write) (string, error) {
	ps := pagesOf(ws, 4096)
	olds := make([]uint32, len(ps))
	// restore sets the first n back.
	restore := func(n int) (err error) {
		for i, p := range ps[:n] {
			var prev uint32
			if r, _, e := procVirtualProtect.Call(p.start, p.size, uintptr(olds[i]), uintptr(unsafe.Pointer(&prev))); r == 0 {
				err = e
			}
		}
		return err
	}
	for i, p := range ps {
		if r, _, err := procVirtualProtect.Call(p.start, p.size, pageExecuteReadWrite, uintptr(unsafe.Pointer(&olds[i]))); r == 0 {
			_ = restore(i)
			return "", fmt.Errorf("trampoline: VirtualProtect rwx: %w", err)
		}
	}
	for _, w := range ws {
		if w.want == nil {
			storeAll([]*write{w})
			flush(w.addr, len(w.b))
		}
	}
	werr := whenQuiet(ws, func() verdict { return storeAll(ws) })

	err := restore(len(ps))
	for _, w := range ws {
		flush(w.addr, len(w.b))
	}
	if werr != nil {
		return "", werr
	}
	mode := "windows stop-the-world, VirtualProtect rwx then restore"
	if err != nil {
		// The jumps are in place; only a page stays writable.
		mode += fmt.Sprintf(" (page left writable: %v)", err)
	}
	return mode, nil
}
