package main

import "syscall"

// waitReaderGone returns true once nobody can read any more what is written to
// fd, a pipe or a socket. For a file it blocks for good. It returns false if
// the system can't tell.
func waitReaderGone(fd uintptr) bool {
	kq, err := syscall.Kqueue()
	if err != nil {
		return false
	}
	defer syscall.Close(kq)
	// EV_CLEAR: once for each time there is room again, not all the while.
	changes, got := make([]syscall.Kevent_t, 1), make([]syscall.Kevent_t, 1)
	syscall.SetKevent(&changes[0], int(fd), syscall.EVFILT_WRITE, syscall.EV_ADD|syscall.EV_CLEAR)
	for {
		n, err := syscall.Kevent(kq, changes, got, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil || n > 0 && got[0].Flags&syscall.EV_ERROR != 0 {
			return false
		}
		if n > 0 && got[0].Flags&syscall.EV_EOF != 0 {
			return true
		}
		changes = nil
	}
}
