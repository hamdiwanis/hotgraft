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

// writeCode makes the page(s) writable (they stay executable), writes b with
// the world stopped, restores the old protection and flushes the instruction
// cache.
//
// The protection changes happen outside the stop: Windows system calls go
// through the scheduler (entersyscall), which must not run while the world is
// stopped. Code on a read-write-execute page still runs normally, and only
// the store itself needs the stop (see quiesce.go for what is checked first).
// Resuming goroutines after the stop goes through the kernel, which
// serializes each core before it runs the new bytes. On arm64 one B
// instruction may be swapped under a running core; a core that still has the
// old instruction cached until the flush runs the old function, which stays
// valid.
func writeCode(addr uintptr, b []byte, check bool) (string, error) {
	const page = 4096
	start := addr &^ (page - 1)
	size := ((addr + uintptr(len(b)) + page - 1) &^ (page - 1)) - start

	var old uint32
	if r, _, err := procVirtualProtect.Call(start, size, pageExecuteReadWrite, uintptr(unsafe.Pointer(&old))); r == 0 {
		return "", fmt.Errorf("trampoline: VirtualProtect rwx: %w", err)
	}
	werr := retry(func() bool {
		w := stopTheWorld(0)
		if check && busyIn(addr, len(b)) {
			startTheWorld(w)
			return false
		}
		storeCode(addr, b)
		startTheWorld(w)
		return true
	})

	var prev uint32
	r, _, err := procVirtualProtect.Call(start, size, uintptr(old), uintptr(unsafe.Pointer(&prev)))
	proc, _, _ := procGetCurrentProcess.Call()
	procFlushInstructionCache.Call(proc, addr, uintptr(len(b)))
	if werr != nil {
		return "", werr
	}
	mode := "windows stop-the-world, VirtualProtect rwx then restore"
	if r == 0 {
		// The jump is in place; only the page stays writable.
		mode += fmt.Sprintf(" (page left writable: %v)", err)
	}
	return mode, nil
}
