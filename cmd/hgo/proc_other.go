//go:build !windows

package main

import (
	"os"
	"syscall"
	"unsafe"
)

// bindToHgo is a no-op outside Windows: hgo stops the program itself on the
// way out, and a killed hgo's program is reparented like any other child.
func bindToHgo(p *os.Process) error { return nil }

// interruptReachesChild reports whether a SIGINT that hgo received also went
// to the program: Ctrl-C in a terminal signals the whole foreground process
// group, and the program is in hgo's group. That needs hgo's standard input
// to be the terminal and hgo's group to be its foreground group; a job a
// script started in the background, or a process another program started
// and signals, reads /dev/null or a pipe and gets the signal alone.
func interruptReachesChild() bool {
	var fg int32
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(syscall.Stdin), uintptr(syscall.TIOCGPGRP), uintptr(unsafe.Pointer(&fg))); e != 0 {
		return false // not a terminal
	}
	return int(fg) == syscall.Getpgrp()
}
