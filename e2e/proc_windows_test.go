//go:build e2e && windows

package e2e

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
)

const exe = ".exe"

var procGenerateConsoleCtrlEvent = syscall.NewLazyDLL("kernel32.dll").NewProc("GenerateConsoleCtrlEvent")

// newGroup starts c in a process group of its own, so interrupt can reach it
// (and the programs it starts) without reaching the test.
func newGroup(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// interrupt sends Ctrl-Break to p's process group; Go programs receive it
// as os.Interrupt.
func interrupt(p *os.Process) error {
	const ctrlBreakEvent = 1
	if r, _, err := procGenerateConsoleCtrlEvent.Call(ctrlBreakEvent, uintptr(p.Pid)); r == 0 {
		return err
	}
	return nil
}

func dumpGoroutines(p *os.Process) { _ = p.Kill() }

// pause does nothing: Windows has no signal for that.
func pause(*testing.T, *os.Process) (resume func()) { return func() {} }
