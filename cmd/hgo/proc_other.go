//go:build !windows

package main

import (
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"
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

// isTerminal reports whether fd is a terminal. /dev/null, a device too, is not.
func isTerminal(fd uintptr) bool {
	var size [4]uint16 // struct winsize
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(syscall.TIOCGWINSZ), uintptr(unsafe.Pointer(&size)))
	return e == 0
}

// linkFolder makes link lead to folder.
func linkFolder(folder, link string) error { return os.Symlink(folder, link) }

// shellCommand returns a command that runs line in the shell, in a process
// group of its own, so that endGroups reaches all that it starts. If hgo is
// killed it is left alone, as the program is.
func shellCommand(line string) *exec.Cmd {
	c := exec.Command("sh", "-c", line)
	c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return c
}

// groupExists reports whether a process is left in the group of pid. Until
// then no other process gets that id.
func groupExists(pid int) bool { return syscall.Kill(-pid, 0) == nil }

// endGroups asks the processes in the groups to exit, and kills those that
// have not within a second.
func endGroups(pids []int) {
	for _, pid := range pids {
		_ = syscall.Kill(-pid, syscall.SIGTERM)
	}
	for t0 := time.Now(); slices.ContainsFunc(pids, groupExists); time.Sleep(5 * time.Millisecond) {
		if time.Since(t0) > time.Second {
			for _, pid := range pids {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
			return
		}
	}
}

// shield keeps Ctrl-C in the terminal from a command that hgo starts.
func shield(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// signalGroup sends a signal to a process that was started with shield, and to
// those that it started.
func signalGroup(p *os.Process, sig os.Signal) {
	if s, ok := sig.(syscall.Signal); ok {
		_ = syscall.Kill(-p.Pid, s)
	}
}
