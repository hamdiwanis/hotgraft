package mmap

import (
	"fmt"
	"unsafe"
)

// Unprotect makes read-only data of the program writable, and restore puts it
// back as it was (a hotgraft addition, for link/methods.go). restore must not
// have the address of a type in it, which internal/heap would take for a sign
// that something uses the type. So it keeps the complement.
func Unprotect(addr, size uintptr) (restore func() error, err error) {
	var old uint32
	if r, _, err := procVirtualProtect.Call(addr, size, pageReadWrite, uintptr(unsafe.Pointer(&old))); r == 0 {
		return nil, fmt.Errorf("VirtualProtect: %w", err)
	}
	hidden, prot := ^addr, old
	return func() error { return virtualProtect(^hidden, size, prot) }, nil
}
