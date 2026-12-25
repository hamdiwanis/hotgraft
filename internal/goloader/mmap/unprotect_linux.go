package mmap

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"strings"
	"syscall"
)

// Unprotect makes read-only data of the program writable, and restore puts it
// back as it was (a hotgraft addition, for link/methods.go).
func Unprotect(addr, size uintptr) (restore func() error, err error) {
	maps, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		return nil, err
	}
	page := uintptr(os.Getpagesize())
	start, end := addr&^(page-1), (addr+size+page-1)&^(page-1)
	type part struct {
		start, size uintptr
		prot        int
	}
	var parts []part
	mprotect := func(p part, prot int) error {
		if _, _, e := syscall.Syscall(syscall.SYS_MPROTECT, p.start, p.size, uintptr(prot)); e != 0 {
			return fmt.Errorf("mprotect: %w", e)
		}
		return nil
	}
	restore = func() error {
		for _, p := range parts {
			if err := mprotect(p, p.prot); err != nil {
				return err
			}
		}
		return nil
	}
	for sc := bufio.NewScanner(bytes.NewReader(maps)); sc.Scan(); {
		var from, to uintptr
		var perm string
		if _, err := fmt.Sscanf(sc.Text(), "%x-%x %s", &from, &to, &perm); err != nil || to <= start || from >= end || strings.Contains(perm, "w") {
			continue
		}
		p := part{start: max(from, start), prot: syscall.PROT_READ}
		p.size = min(to, end) - p.start
		if strings.Contains(perm, "x") {
			p.prot |= syscall.PROT_EXEC
		}
		if err := mprotect(p, p.prot|syscall.PROT_WRITE); err != nil {
			_ = restore()
			return nil, err
		}
		parts = append(parts, p)
	}
	return restore, nil
}
