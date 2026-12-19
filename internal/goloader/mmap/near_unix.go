//go:build (darwin && (arm64 || amd64)) || linux

package mmap

import "syscall"

// stepSize is one page on darwin/arm64 and a multiple of the 4 KiB page
// elsewhere.
const stepSize = 16 << 10

func syscallMmapAnon(size, prot int) ([]byte, error) {
	return syscall.Mmap(-1, 0, size, prot, syscall.MAP_PRIVATE|syscall.MAP_ANON)
}

func syscallMunmap(b []byte) error { return syscall.Munmap(b) }
