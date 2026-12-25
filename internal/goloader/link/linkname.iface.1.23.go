//go:build go1.23 && !go1.29
// +build go1.23,!go1.29

package link

import (
	"unsafe"
)

var (
	itabAdd func(m *itab) = nil

	// hotgraft: pointers to the runtime's own variables. Upstream copied the
	// lock word (so itabAdd ran under a private lock, racing the runtime's
	// getitab) and the table pointer (which itabAdd replaces when it grows).
	itabTablePtr **itabTableType = nil
	itabLock     *mutex          = nil
)

func addIfaceLinkName(symPtr map[string]uintptr) {
	*(*uintptr)(unsafe.Pointer(&itabAdd)) = getFuncPointer(symPtr, "runtime.itabAdd")
	itabTablePtr = (**itabTableType)(getVarPointer(symPtr, "runtime.itabTable"))
	itabLock = (*mutex)(getVarPointer(symPtr, "runtime.itabLock"))
}
