//go:build darwin && (arm64 || amd64)

package mmap

import (
	"os"
	"runtime"
	"syscall"
)

// hotgraft: upstream used MAP_JIT with per-thread write/execute toggles. Code
// is now mapped read-write near the host (see near.go) and switched to
// read-execute once, when Load has finished writing it. Plain anonymous
// memory can be made executable in processes without the hardened runtime,
// which covers `go build` dev binaries.

// MakeThreadJITCodeExecutable makes the loaded code read+execute.
func MakeThreadJITCodeExecutable(ptr uintptr, len int) {
	if ptr == 0 || len == 0 {
		return
	}
	makeExec(ptr, len)
}

// Mmap returns read-write code memory from the pool, within direct call range
// of the host (B/BL on arm64, CALL rel32 on amd64).
func Mmap(size int) ([]byte, error) {
	return poolAlloc(size)
}

// MmapData returns read-write memory within reach of the host's code: ADRP
// range (+-4 GiB) on arm64, RIP-relative range (+-2 GiB) on amd64.
func MmapData(size int) ([]byte, error) {
	reach := uintptr(2 << 30)
	if runtime.GOARCH == "amd64" {
		reach = 1536 << 20
	}
	return mapData(size, syscall.PROT_READ|syscall.PROT_WRITE, reach)
}

func Munmap(b []byte) (err error) {
	if inPool(b) {
		return nil // pool memory is never reused: goroutines may still run it
	}
	err = syscall.Munmap(b)
	if err != nil {
		err = os.NewSyscallError("syscall.Munmap", err)
	}
	return
}
