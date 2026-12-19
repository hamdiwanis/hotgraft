//go:build !cgo && !windows

package libdl

import "errors"

// Without cgo there is no dlopen. hgo itself never loads code; a program
// whose patches need a C library is built with cgo.
var errNoCgo = errors.New("libdl: built without cgo, cannot load shared libraries")

func Open(libName string) (uintptr, error) { return 0, errNoCgo }

func LookupSymbol(handle uintptr, symName string) (uintptr, error) { return 0, errNoCgo }
