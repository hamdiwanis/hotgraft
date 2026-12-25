package main

import (
	"syscall"
	"unsafe"
)

// waitReaderGone returns true once nobody can read any more what is written to
// fd, a pipe or a socket. For a file it blocks for good. It returns false if
// the system can't tell.
func waitReaderGone(fd uintptr) bool {
	// struct pollfd. An error or a hangup is reported without asking.
	p := struct {
		fd              int32
		events, revents int16
	}{fd: int32(fd)}
	for {
		// Linux on arm64 has no poll, only ppoll.
		_, _, e := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, 0, 0, 0, 0)
		if e != syscall.EINTR {
			return e == 0
		}
	}
}
