// Package heap knows the type of each value on the program's heap, and finds
// those with the fields that a struct type had before an edit. It is for hgo's
// -struct-fields, which is experimental and off by default.
//
// The runtime doesn't keep the types of small values. But it has a function
// that it calls after each allocation if one of the GODEBUG options for that is
// on, runtime.postMallocgcDebug, with the address and the type. Start puts a
// jump to a function of this package there and turns the calls on. That
// function notes the type in a table that is as sparse as the heap. A value
// that was there before, when the program had only just started, has none.
package heap

import (
	"errors"
	"sync/atomic"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

//go:linkname postMallocgcDebug runtime.postMallocgcDebug
func postMallocgcDebug(x unsafe.Pointer, elemsize uintptr, typ unsafe.Pointer)

//go:linkname debug runtime.debug
var debug [256]byte

//go:linkname persistentalloc runtime.persistentalloc
func persistentalloc(size, align uintptr, stat *uint64) unsafe.Pointer

// The table has a word for every eight bytes of the heap, in chunks for 64 MiB
// of it each. Only the parts for memory where values begin are ever touched.
const (
	chunkBits = 26
	chunkSize = 1 << chunkBits
	addrBits  = 48
	chunks    = 1 << (addrBits - chunkBits)
)

type (
	index [chunks]unsafe.Pointer // to a chunk
	chunk [chunkSize / 8]uintptr // the address of a type
)

const (
	unknown = 0 // from before Start
	untyped = 1 // the runtime was not told: no pointers in it
)

var (
	table *index
	stat  uint64 // for the runtime's statistics
	probe *[3]*byte
)

// noted is what the runtime calls after each allocation. It may not allocate.
func noted(x unsafe.Pointer, elemsize uintptr, typ unsafe.Pointer) {
	p := uintptr(x)
	if elemsize == 0 {
		// Another small value without pointers in the block of an earlier one.
		// Search doesn't look for types that such a value can have.
		return
	}
	if elemsize > 512 && p&15 == 8 {
		p -= 8 // The runtime puts the type of a larger value in front of it.
	}
	if p>>addrBits != 0 {
		return
	}
	slot := &table[p>>chunkBits]
	c := (*chunk)(atomic.LoadPointer(slot))
	if c == nil {
		n := persistentalloc(unsafe.Sizeof(chunk{}), 8, &stat)
		if !atomic.CompareAndSwapPointer(slot, nil, n) {
			n = atomic.LoadPointer(slot) // the other one is lost
		}
		c = (*chunk)(n)
	}
	t := uintptr(typ)
	if t == 0 {
		t = untyped
	}
	c[p%chunkSize/8] = t
}

// typeAt returns what was noted for the value that begins at p.
func typeAt(p uintptr) uintptr {
	if p>>addrBits != 0 {
		return unknown
	}
	c := (*chunk)(atomic.LoadPointer(&table[p>>chunkBits]))
	if c == nil {
		return unknown
	}
	return c[p%chunkSize/8]
}

// On reports whether Start has succeeded.
func On() bool { return table != nil }

var errVersion = errors.New("this version of Go is not supported")

// Start begins to note the types.
func Start() error {
	if On() {
		return nil
	}
	if unsafe.Sizeof(uintptr(0)) != 8 || debug[debugMalloc] > 1 {
		return errVersion
	}
	table = (*index)(persistentalloc(unsafe.Sizeof(index{}), 8, &stat))
	_, err := trampoline.RedirectAll([]trampoline.Jump{{From: entry(postMallocgcDebug), To: entry(noted)}})
	if err != nil {
		table = nil
		return err
	}
	was := debug[debugMalloc]
	debug[debugMalloc] = 1
	// See whether that was the right place.
	probe = new([3]*byte)
	if t := typeAt(uintptr(unsafe.Pointer(probe))); t == unknown || at(t).size != unsafe.Sizeof(*probe) || !mirrored(probe) {
		debug[debugMalloc] = was
		table = nil
		return errVersion
	}
	return nil
}

// entry returns the address of the code of f.
func entry(f func(unsafe.Pointer, uintptr, unsafe.Pointer)) uintptr {
	return **(**uintptr)(unsafe.Pointer(&f))
}

// mirrored reports whether mspan is right about the span of p.
func mirrored(p *[3]*byte) bool {
	addr := uintptr(unsafe.Pointer(p))
	s := spanOfHeap(addr)
	return s.size == unsafe.Sizeof(*p) && s.class&1 == 0 && s.start+(addr-s.start)/s.size*s.size == addr &&
		s.count > 0 && uintptr(s.count) <= s.pages*pageSize/s.size
}
