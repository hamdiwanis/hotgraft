package trampoline

import (
	"fmt"
	"sync/atomic"
	"syscall"
	"unsafe"
)

// writeCode makes the page(s) read+write+execute, copies b in, and sets them
// back to read+execute. Linux allows RWX mappings unless a security module
// forbids it, so the code stays executable during the write.
func writeCode(addr uintptr, b []byte) (string, error) {
	page := uintptr(syscall.Getpagesize())
	start := addr &^ (page - 1)
	end := (addr + uintptr(len(b)) + page - 1) &^ (page - 1)
	mem := code(start, int(end-start))
	if err := syscall.Mprotect(mem, syscall.PROT_READ|syscall.PROT_WRITE|syscall.PROT_EXEC); err != nil {
		return "", fmt.Errorf("trampoline: mprotect rwx: %w", err)
	}
	storeCode(addr, b)
	if err := syscall.Mprotect(mem, syscall.PROT_READ|syscall.PROT_EXEC); err != nil {
		return "", fmt.Errorf("trampoline: mprotect rx: %w", err)
	}
	flushICache(addr, len(b))
	return "linux mprotect rwx then rx", nil
}

// storeCode writes b at addr. When b fits in the aligned 8-byte word at addr
// (Go aligns function entries, and short jumps are 4 or 5 bytes) it is one
// atomic store, so a core running the function sees either the old or the new
// instruction, never half of each.
func storeCode(addr uintptr, b []byte) {
	if addr%8 != 0 || len(b) > 8 {
		copy(code(addr, len(b)), b)
		return
	}
	var w [8]byte
	copy(w[:], code(addr, 8))
	copy(w[:], b)
	atomic.StoreUint64((*uint64)(unsafe.Pointer(addr)), *(*uint64)(unsafe.Pointer(&w[0])))
}
