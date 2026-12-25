//go:build (darwin && (arm64 || amd64)) || linux || windows

package mmap

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"unsafe"
)

// ErrPoolFull is returned when the code pool has no room left for a module.
// Loaded code is never freed (a goroutine, closure or string may still point
// into it), so the program must restart to patch again.
var ErrPoolFull = errors.New("code pool full")

// hotgraft: the code pool. Loaded code must be within direct branch range of
// the host (see near.go for why). On macOS the address space right after the
// binary is quickly taken by the runtime's and malloc's reservations, and the
// space below it is outside the task's map, so probing for free pages is slow
// and soon fails. Instead the binary reserves the space itself: codePool is a
// zero-filled array in the program's BSS, which the linker places after the
// code, the read-only data and most variables. It costs no file size and no
// memory until used. On first use the pool's pages are replaced with a fresh
// anonymous mapping that may be made executable (BSS is never executable), and
// loaded code is carved from it.

const (
	poolSize = 48 << 20 // keeps pool + a typical dev binary within arm64's +-128 MiB
	// poolSlack leaves room to align the pool to the page size: 16 KiB on
	// darwin/arm64, up to 64 KiB on linux/arm64.
	poolSlack = 64 << 10
)

var codePool [poolSize + poolSlack]byte

// poolAlign is the unit pool pages are carved in: the system page size, at
// least 16 KiB.
var poolAlign = uintptr(max(16<<10, os.Getpagesize()))

var pool struct {
	once            sync.Once
	err             error
	base, next, end uintptr
	limit           uintptr // usable bytes: poolSize, or less with HOTGRAFT_POOL_LIMIT (for tests)
}

func poolAlloc(size int) ([]byte, error) {
	pool.once.Do(func() {
		start := uintptr(unsafe.Pointer(&codePool[0]))
		pool.base = (start + poolAlign - 1) &^ (poolAlign - 1)
		pool.end = (start + uintptr(len(codePool))) &^ (poolAlign - 1)
		pool.end = min(pool.end, pool.base+poolSize)
		pool.next = pool.base
		pool.limit = pool.end - pool.base
		if n, err := strconv.Atoi(os.Getenv("HOTGRAFT_POOL_LIMIT")); err == nil && n > 0 && uintptr(n) < pool.limit {
			pool.limit = uintptr(n)
		}
		pool.err = replacePool(pool.base, pool.end-pool.base)
	})
	if pool.err != nil {
		return nil, fmt.Errorf("mmap: code pool: %w", pool.err)
	}
	n := (uintptr(size) + poolAlign - 1) &^ (poolAlign - 1)
	if pool.next+n > pool.base+pool.limit {
		return nil, fmt.Errorf("mmap: %w (%d KiB of patches loaded)", ErrPoolFull, (pool.next-pool.base)>>10)
	}
	p := pool.next
	pool.next += n
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), size), nil
}

// PoolUsage returns the bytes of the code pool in use and its size.
func PoolUsage() (used, size uintptr) {
	if pool.base == 0 {
		return 0, poolSize
	}
	return pool.next - pool.base, pool.limit
}

// inPool reports whether b was allocated from the pool (pool memory is never
// unmapped).
func inPool(b []byte) bool {
	if len(b) == 0 {
		return false
	}
	return InPool(uintptr(unsafe.Pointer(&b[0])))
}

// InPool reports whether p is an address in the pool.
func InPool(p uintptr) bool { return p >= pool.base && p < pool.end }
