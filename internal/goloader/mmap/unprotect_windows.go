package mmap

import (
	"fmt"
	"unsafe"
)

// Unprotect makes read-only data of the program writable, and restore puts it
// back as it was (a hotgraft addition, for link/methods.go).
func Unprotect(addr, size uintptr) (restore func() error, err error) {
	var old uint32
	if r, _, err := procVirtualProtect.Call(addr, size, pageReadWrite, uintptr(unsafe.Pointer(&old))); r == 0 {
		return nil, fmt.Errorf("VirtualProtect: %w", err)
	}
	return func() error { return virtualProtect(addr, size, old) }, nil
}
