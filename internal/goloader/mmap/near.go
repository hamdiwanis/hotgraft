//go:build (darwin && (arm64 || amd64)) || linux || windows

package mmap

import (
	"fmt"
	"os"
	"reflect"
	"runtime"
	"unsafe"
)

// hotgraft: loaded code must be within direct branch range of the host binary.
// Otherwise goloader routes calls through stubs: on arm64 "LDR X27, [PC+8];
// BR X27", which breaks if the goroutine is async-preempted between the two
// instructions (the runtime does not preserve X27), and on amd64 a rewritten
// morestack sequence. Both were seen to hang or crash. So code and data are
// placed near the host, below or above it, and Load fails clearly when there
// is no room, instead of falling back to far code.
//
// Code comes from the pool in pool.go. Data has a much larger reach, so it is
// mapped anywhere and checked (mapData); probing near addresses is only a
// fallback, and the pool the last one. Each probed address is claimed exactly (allocFixed fails if any
// part is in use), so nothing already mapped is ever replaced.

var anchor byte // a host global: its address is just past the host's text

// step is the search granularity for fixed mappings (stepSize, per platform).
const step = stepSize

var debugNear = os.Getenv("HOTGRAFT_DEBUG_MMAP") != ""

// hostRange returns approximate bounds of the host's text: runtime code comes
// first in a Go binary, and globals follow the text.
func hostRange() (low, high uintptr) {
	low = reflect.ValueOf(runtime.GC).Pointer()
	high = uintptr(unsafe.Pointer(&anchor))
	return low, high
}

// mapNear maps size bytes so that every byte is within reach of all of
// [low, high], trying the closest free addresses first.
func mapNear(size int, prot int, reach uintptr) ([]byte, error) {
	low, high := hostRange()
	sz := (uintptr(size) + step - 1) &^ (step - 1)
	above := (high + step) &^ (step - 1)
	below := (low &^ (step - 1)) - sz
	for d := uintptr(0); d < reach; d += step {
		// above: the far end of the mapping must stay within reach of low
		if a := above + d; a+sz-low < reach {
			if b, ok := tryAt(a, size, prot); ok {
				return b, nil
			}
		}
		// below: the start must stay within reach of high
		if below > d && high-(below-d) < reach {
			if b, ok := tryAt(below-d, size, prot); ok {
				return b, nil
			}
		}
	}
	return nil, fmt.Errorf("mmap: no free memory within %d MiB of the program's code; restart to continue patching", reach>>20)
}

func tryAt(addr uintptr, size, prot int) ([]byte, bool) {
	err := allocFixed(addr, uintptr(size), prot)
	if debugNear {
		fmt.Fprintf(os.Stderr, "hotgraft mapNear: try %#x size %d: %v\n", addr, size, err)
	}
	if err != nil {
		return nil, false
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), size), true
}

// mapData maps size bytes of read-write memory within reach of the host:
// first wherever the kernel likes, then by probing. If all of it is taken, the
// data goes into the code pool. That happens on macOS with amd64, where the
// runtime's own reservations, more than 1 GiB, follow the program, and then the
// table of package heap, which has the size of the Go heap.
func mapData(size int, prot int, reach uintptr) ([]byte, error) {
	low, high := hostRange()
	if b, err := syscallMmapAnon(size, prot); err == nil {
		p := uintptr(unsafe.Pointer(&b[0]))
		if (p >= high && p+uintptr(size)-low < reach) || (p < low && high-p < reach) {
			return b, nil
		}
		_ = syscallMunmap(b)
	}
	b, err := mapNear(size, prot, reach)
	if err != nil {
		if p, poolErr := poolAlloc(size); poolErr == nil {
			return p, nil
		}
	}
	return b, err
}
