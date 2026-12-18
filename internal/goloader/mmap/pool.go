//go:build (darwin && arm64) || linux

package mmap

import (
	"fmt"
	"sync"
	"unsafe"
)

// hotgraft: the code pool. Loaded code must be within direct branch range of
// the host (see near.go for why). On macOS the address space right after the
// binary is quickly taken by the runtime's and malloc's reservations, and the
// space below it is outside the task's map, so probing for free pages is slow
// and soon fails. Instead the binary reserves the space itself: codePool is a
// zero-filled array in the program's BSS, which the linker places right after
// the code. It costs no file size and no memory until used. On first use the
// pool's pages are replaced with a fresh anonymous mapping that may be made
// executable (BSS is never executable), and loaded code is carved from it.

const (
	poolSize  = 48 << 20 // keeps pool + a typical dev binary within arm64's +-128 MiB
	poolAlign = 16 << 10 // page size on darwin/arm64, a multiple of it elsewhere
)

var codePool [poolSize + poolAlign]byte

var pool struct {
	once            sync.Once
	err             error
	base, next, end uintptr
}

func poolAlloc(size int) ([]byte, error) {
	pool.once.Do(func() {
		pool.base = (uintptr(unsafe.Pointer(&codePool[0])) + poolAlign - 1) &^ (poolAlign - 1)
		pool.next, pool.end = pool.base, pool.base+poolSize
		pool.err = replacePool(pool.base, poolSize)
	})
	if pool.err != nil {
		return nil, fmt.Errorf("mmap: code pool: %w", pool.err)
	}
	n := (uintptr(size) + poolAlign - 1) &^ (poolAlign - 1)
	if pool.next+n > pool.end {
		return nil, fmt.Errorf("mmap: code pool full (%d MiB of patches loaded); restart to continue patching", poolSize>>20)
	}
	p := pool.next
	pool.next += n
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), size), nil
}

// inPool reports whether b was allocated from the pool (pool memory is never
// unmapped).
func inPool(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	p := uintptr(unsafe.Pointer(&b[0]))
	return p >= pool.base && p < pool.end
}
