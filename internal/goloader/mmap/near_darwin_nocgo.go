//go:build darwin && !cgo

package mmap

import "errors"

// Without cgo there is no Mach VM API: hgo itself, which only reads objects,
// builds; a program cannot load code.
var errNoCgo = errors.New("mmap: built without cgo, cannot map code")

func allocFixed(addr, size uintptr, prot int) error { return errNoCgo }

func makeExec(addr uintptr, size int) {}

func replacePool(base, size uintptr) error { return errNoCgo }

func Unprotect(addr, size uintptr) (restore func() error, err error) { return nil, errNoCgo }
