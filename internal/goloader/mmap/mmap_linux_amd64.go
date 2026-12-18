//go:build linux && amd64
// +build linux,amd64

package mmap

import (
	"os"
	"syscall"
	"unsafe"
)

func MakeThreadJITCodeExecutable(ptr uintptr, len int) {
}

// hotgraft: loaded code must sit within +-2 GiB of the host binary, so that
// calls and RIP-relative references to host symbols fit in 32 bits and need no
// instruction rewriting. Upstream relies on MAP_32BIT, which only works when
// the host is also in the low 2 GiB (non-PIE) and which some environments
// ignore (Rosetta). We first try explicit hints just above the host's data,
// then fall back to MAP_32BIT.

var anchor byte // a host global; its address locates the host's data segment

const (
	hintStep  = 64 << 20  // try every 64 MiB
	hintLimit = 1536 << 20 // up to 1.5 GiB above the anchor
)

var nextHint uintptr

func mapNear(size int, prot int) ([]byte, error) {
	base := (uintptr(unsafe.Pointer(&anchor)) + hintStep) &^ (hintStep - 1)
	if nextHint == 0 {
		nextHint = base
	}
	for hint := nextHint; hint < base+hintLimit; hint += hintStep {
		addr, _, errno := syscall.Syscall6(syscall.SYS_MMAP, hint, uintptr(size), uintptr(prot),
			syscall.MAP_PRIVATE|syscall.MAP_ANON, ^uintptr(0), 0)
		if errno != 0 {
			continue
		}
		if addr == hint {
			nextHint = hint + (uintptr(size)+hintStep-1)&^(hintStep-1)
			return unsafe.Slice((*byte)(unsafe.Pointer(addr)), size), nil
		}
		syscall.Syscall(syscall.SYS_MUNMAP, addr, uintptr(size), 0)
	}
	data, err := syscall.Mmap(0, 0, size, prot, syscall.MAP_PRIVATE|syscall.MAP_ANON|syscall.MAP_32BIT)
	if err != nil {
		err = os.NewSyscallError("syscall.Mmap", err)
	}
	return data, err
}

func Mmap(size int) ([]byte, error) {
	return mapNear(size, syscall.PROT_READ|syscall.PROT_WRITE|syscall.PROT_EXEC)
}

func MmapData(size int) ([]byte, error) {
	return mapNear(size, syscall.PROT_READ|syscall.PROT_WRITE)
}

func Munmap(b []byte) (err error) {
	err = syscall.Munmap(b)
	if err != nil {
		err = os.NewSyscallError("syscall.Munmap", err)
	}
	return
}
