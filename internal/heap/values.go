package heap

import (
	"runtime"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

//go:linkname isSweepDone runtime.isSweepDone
func isSweepDone() bool

// Value is a value on the heap.
type Value struct {
	Type Type
	At   unsafe.Pointer
}

// Values returns the values that were allocated with one of the types, but not
// those that are only a part of another one. It returns no more than limit, and
// none if it can't tell. The program can already have dropped some of them.
func Values(types []Type, limit int) []Value {
	out := make([]Value, limit)
	for range 3 {
		// Memory that is to be swept must not be referred to again. All that a
		// span has when the sweep is done was in use in the last cycle, or is
		// newer, and what is in out stays.
		runtime.GC()
		n := -1
		trampoline.Stopped(func() { n = collect(types, out) })
		if n >= 0 {
			return out[:n]
		}
	}
	return nil
}

// collect fills out, and returns how many there are, or -1. The world has to be
// stopped, so it may not allocate.
func collect(types []Type, out []Value) int {
	if gcphase != 0 || !isSweepDone() {
		return -1
	}
	n := 0
	eachSpan(func(span *mspan) {
		for i := range uintptr(span.count) {
			p := span.start + i*span.size
			t := Type(typeAt(p))
			if n == len(out) || !contains(types, t) || isFree(span, i) {
				continue
			}
			if headed(p, span.size) {
				p += 8
			}
			out[n] = Value{t, *(*unsafe.Pointer)(unsafe.Pointer(&p))}
			n++
		}
	})
	return n
}

// eachSpan calls f for the spans that have values from after Start.
func eachSpan(f func(*mspan)) {
	for i := range table {
		if table[i] == nil {
			continue
		}
		base := uintptr(i) << chunkBits
		for p := base; p < base+chunkSize; {
			span := spanOfHeap(p)
			if span == nil {
				p += pageSize
				continue
			}
			f(span)
			p = span.start + span.pages*pageSize
		}
	}
}
