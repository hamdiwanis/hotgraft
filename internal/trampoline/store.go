package trampoline

import (
	"sync/atomic"
	"unsafe"
)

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
