//go:build linux && arm64

package mmap

import (
	"os"
	"syscall"
)

// MakeThreadJITCodeExecutable publishes freshly written code to every core
// (hotgraft): the pool is mapped read-write-execute, but arm64 instruction
// caches are not kept coherent with stores, so the new code must be cleaned
// from the data cache and invalidated in the instruction caches before any
// core runs it.
func MakeThreadJITCodeExecutable(ptr uintptr, len int) {
	if ptr == 0 || len <= 0 {
		return
	}
	flushICache(ptr, len)
}

// flushICache cleans [addr, addr+n) to the point of unification and
// invalidates it in all instruction caches (icache_linux_arm64.s).
//
//go:noescape
func flushICache(addr uintptr, n int)

// hotgraft: code from the pool (B/BL range) and data within ADRP range of
// the host, see pool.go and near.go.
func Mmap(size int) ([]byte, error) {
	return poolAlloc(size)
}

func MmapData(size int) ([]byte, error) {
	return mapData(size, syscall.PROT_READ|syscall.PROT_WRITE, 2<<30)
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
