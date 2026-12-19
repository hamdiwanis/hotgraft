//go:build e2e && !windows

package e2e

import (
	"os"
	"os/exec"
	"syscall"
)

const exe = ""

func newGroup(c *exec.Cmd) {}

// interrupt asks p to stop, as Ctrl-C would.
func interrupt(p *os.Process) error { return p.Signal(syscall.SIGINT) }

// dumpGoroutines makes a Go program print its goroutines and exit.
func dumpGoroutines(p *os.Process) { _ = p.Signal(syscall.SIGQUIT) }
