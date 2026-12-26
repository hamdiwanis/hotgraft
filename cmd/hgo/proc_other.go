//go:build !windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// guardScript ends what hgo leaves behind if it is killed, as hgo itself does on
// the way out: it asks the processes to exit, and kills those that have not
// after 5 seconds. Every line it reads has all of them, as arguments for kill.
// Only hgo has the other end of the pipe, so the last line is read when hgo is
// gone, however it ended.
const guardScript = `while read -r line; do all=$line; done
for p in $all; do kill -TERM $p; done
for i in 1 2 3 4 5; do
	left=
	for p in $all; do kill -0 $p && left="$left $p"; done
	all=$left
	[ -n "$all" ] || exit 0
	sleep 1
done
for p in $all; do kill -KILL $p; done`

// guard is a shell that runs guardScript. It is a process of its own since
// nothing in a process can act after SIGKILL, and one for all, also for those
// that have no agent: -on-patch commands and go test.
var guard struct {
	sync.Mutex
	pipe *os.File // nil until there is something to guard
	all  []string // what it was told last
}

// bindToHgo makes p end when hgo ends, and what it started too if p has a
// process group of its own. Call it before waiting for p, and release after
// that: until then no other process gets the id.
func bindToHgo(p *os.Process) error {
	guard.Lock()
	defer guard.Unlock()
	if guard.pipe == nil {
		if err := startGuard(); err != nil {
			return fmt.Errorf("what hgo starts will go on if hgo is killed: %w", err)
		}
	}
	guard.all = append(guard.all, guarded(p.Pid))
	return tellGuard()
}

// guarded returns the argument for kill that stands for a process, or for its
// group if it leads one.
func guarded(pid int) string {
	if group, err := syscall.Getpgid(pid); err == nil && group == pid {
		return strconv.Itoa(-pid)
	}
	return strconv.Itoa(pid)
}

// release takes back bindToHgo, for a process that has ended or a group that is
// empty.
func release(pid int) {
	guard.Lock()
	defer guard.Unlock()
	n := len(guard.all)
	guard.all = slices.DeleteFunc(guard.all, func(p string) bool { return strings.TrimPrefix(p, "-") == strconv.Itoa(pid) })
	if len(guard.all) < n {
		_ = tellGuard()
	}
}

func startGuard() error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	c := exec.Command("sh", "-c", guardScript)
	c.Stdin, c.Dir = r, "/" // not a folder that someone may want to unmount
	shield(c)               // it has to outlive hgo, also if a signal is for hgo's group
	if err := c.Start(); err != nil {
		w.Close()
		return err
	}
	go func() { _ = c.Wait() }()
	guard.pipe = w
	return nil
}

// tellGuard writes the line in one piece: hgo can be killed at any moment.
func tellGuard() error {
	_, err := guard.pipe.WriteString(strings.Join(guard.all, " ") + "\n")
	return err
}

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
// group of its own, so that endGroups reaches all that it starts.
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
