//go:build windows && (amd64 || arm64)

package mmap

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

// hotgraft: Windows. Code comes from the same in-binary pool as on the other
// platforms (pool.go), made executable with VirtualProtect. Data is allocated
// with VirtualAlloc within reach of the program's code (near.go). Windows
// reserves address space in 64 KiB units, so fixed allocations step by that.

const stepSize = 64 << 10 // allocation granularity

const (
	memCommit            = 0x1000
	memReserve           = 0x2000
	memRelease           = 0x8000
	pageReadWrite        = 0x04
	pageExecuteRead      = 0x20
	pageExecuteReadWrite = 0x40
)

var (
	kernel32                  = syscall.NewLazyDLL("kernel32.dll")
	procVirtualAlloc          = kernel32.NewProc("VirtualAlloc")
	procVirtualFree           = kernel32.NewProc("VirtualFree")
	procVirtualProtect        = kernel32.NewProc("VirtualProtect")
	procFlushInstructionCache = kernel32.NewProc("FlushInstructionCache")
	procGetCurrentProcess     = kernel32.NewProc("GetCurrentProcess")
)

func virtualAlloc(addr, size uintptr, prot uint32) (uintptr, error) {
	r, _, err := procVirtualAlloc.Call(addr, size, memReserve|memCommit, uintptr(prot))
	if r == 0 {
		return 0, fmt.Errorf("VirtualAlloc: %w", err)
	}
	return r, nil
}

func virtualFree(addr uintptr) error {
	if r, _, err := procVirtualFree.Call(addr, 0, memRelease); r == 0 {
		return fmt.Errorf("VirtualFree: %w", err)
	}
	return nil
}

func virtualProtect(addr, size uintptr, prot uint32) error {
	var old uint32
	if r, _, err := procVirtualProtect.Call(addr, size, uintptr(prot), uintptr(unsafe.Pointer(&old))); r == 0 {
		return fmt.Errorf("VirtualProtect: %w", err)
	}
	return nil
}

func flushICache(addr, size uintptr) {
	proc, _, _ := procGetCurrentProcess.Call()
	procFlushInstructionCache.Call(proc, addr, size)
}

// allocFixed allocates exactly at addr (a multiple of stepSize), or fails.
func allocFixed(addr, size uintptr, prot int) error {
	got, err := virtualAlloc(addr, size, uint32(prot))
	if err != nil {
		return err
	}
	if got != addr {
		_ = virtualFree(got)
		return errors.New("VirtualAlloc: placed elsewhere")
	}
	return nil
}

func syscallMmapAnon(size, prot int) ([]byte, error) {
	p, err := virtualAlloc(0, uintptr(size), uint32(prot))
	if err != nil {
		return nil, err
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(p)), size), nil
}

func syscallMunmap(b []byte) error { return virtualFree(uintptr(unsafe.Pointer(&b[0]))) }

// replacePool makes the pool's BSS pages writable and executable. The pool
// is part of the program's image, so the pages are already there.
func replacePool(base, size uintptr) error {
	return virtualProtect(base, size, pageExecuteReadWrite)
}

func makeExec(addr uintptr, size int) {
	_ = virtualProtect(addr, uintptr(size), pageExecuteRead)
	flushICache(addr, uintptr(size))
}

// MakeThreadJITCodeExecutable makes the loaded code read+execute.
func MakeThreadJITCodeExecutable(ptr uintptr, len int) {
	if ptr == 0 || len == 0 {
		return
	}
	makeExec(ptr, len)
}

// Mmap returns read-write-execute code memory from the pool, within direct
// call range of the program (CALL rel32 on amd64, BL on arm64).
func Mmap(size int) ([]byte, error) {
	return poolAlloc(size)
}

// MmapData returns read-write memory within reach of the program's code:
// RIP-relative range on amd64, ADRP range on arm64.
func MmapData(size int) ([]byte, error) {
	reach := uintptr(2 << 30)
	if runtime.GOARCH == "amd64" {
		reach = 1536 << 20
	}
	return mapData(size, pageReadWrite, reach)
}

func Munmap(b []byte) error {
	if len(b) == 0 || inPool(b) {
		return nil // pool memory is never reused: goroutines may still run it
	}
	return syscallMunmap(b)
}
