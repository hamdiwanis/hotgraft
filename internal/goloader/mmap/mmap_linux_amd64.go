//go:build linux && amd64
// +build linux,amd64

package mmap

import (
	"os"
	"syscall"
)

func MakeThreadJITCodeExecutable(ptr uintptr, len int) {
}

// hotgraft: code from the pool and data within +-2 GiB of the host (CALL
// rel32 and RIP-relative reach), see pool.go and near.go.
func Mmap(size int) ([]byte, error) {
	return poolAlloc(size)
}

func MmapData(size int) ([]byte, error) {
	return mapData(size, syscall.PROT_READ|syscall.PROT_WRITE, 1536<<20)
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
