//go:build (darwin && (arm64 || amd64)) || linux || windows

package mmap

import (
	"errors"
	"fmt"
	"os"
	"slices"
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

// PoolAlign is the unit pool pages are carved in: the system page size, at
// least 16 KiB.
var PoolAlign = uintptr(max(16<<10, os.Getpagesize()))

var pool struct {
	once            sync.Once
	err             error
	base, next, end uintptr
	limit           uintptr   // usable bytes: poolSize, or less with HOTGRAFT_POOL_LIMIT (for tests)
	taken           []uintptr // pages that PoolPage gave away, sorted
}

// Pool returns where the pool is, a variable of the program.
func Pool() (start, end uintptr) {
	start = uintptr(unsafe.Pointer(&codePool[0]))
	return start, start + uintptr(len(codePool))
}

func openPool() error {
	pool.once.Do(func() {
		start := uintptr(unsafe.Pointer(&codePool[0]))
		pool.base = (start + PoolAlign - 1) &^ (PoolAlign - 1)
		pool.end = (start + uintptr(len(codePool))) &^ (PoolAlign - 1)
		pool.end = min(pool.end, pool.base+poolSize)
		pool.next = pool.base
		pool.limit = pool.end - pool.base
		if n, err := strconv.Atoi(os.Getenv("HOTGRAFT_POOL_LIMIT")); err == nil && n > 0 && uintptr(n) < pool.limit {
			pool.limit = uintptr(n)
		}
		if pool.err = replacePool(pool.base, pool.end-pool.base); pool.err != nil {
			pool.err = fmt.Errorf("mmap: code pool: %w", pool.err)
		}
	})
	return pool.err
}

func poolAlloc(size int) ([]byte, error) {
	if err := openPool(); err != nil {
		return nil, err
	}
	n := (uintptr(size) + PoolAlign - 1) &^ (PoolAlign - 1)
	for _, p := range pool.taken {
		if p < pool.next+n && pool.next < p+PoolAlign {
			pool.next = p + PoolAlign
		}
	}
	if pool.next+n > pool.base+pool.limit {
		return nil, fmt.Errorf("mmap: %w (%d KiB of patches loaded)", ErrPoolFull, (pool.next-pool.base)>>10)
	}
	p := pool.next
	pool.next += n
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), size), nil
}

// PoolRange returns where the pool is.
func PoolRange() (start, end uintptr, err error) {
	if err := openPool(); err != nil {
		return 0, 0, err
	}
	return pool.base, pool.end, nil
}

// PoolPage returns the page of the pool that has the address p, for code that
// has to be at certain addresses. It is nil if the page is in use. Take high
// addresses first: what is loaded later goes around these pages.
func PoolPage(p uintptr) []byte {
	if openPool() != nil || !InPool(p) {
		return nil
	}
	p &^= PoolAlign - 1
	i, taken := slices.BinarySearch(pool.taken, p)
	if p < pool.next || taken {
		return nil
	}
	pool.taken = slices.Insert(pool.taken, i, p)
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), PoolAlign)
}

// PoolUsage returns the bytes of the code pool in use and its size.
func PoolUsage() (used, size uintptr) {
	if pool.base == 0 {
		return 0, poolSize
	}
	used = pool.next - pool.base
	for _, p := range pool.taken {
		if p >= pool.next {
			used += PoolAlign
		}
	}
	return used, pool.limit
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
