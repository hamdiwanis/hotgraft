//go:build e2e && !windows

package e2e

import (
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestHangup closes the terminal: hgo ends, and the program with it.
func TestHangup(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.25\n",
		"main.go": serve("", "os.Getpid()", ""),
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	pid, err := strconv.Atoi(strings.TrimSpace(s.Body("/")))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.cmd.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			break
		}
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("the program is still running")
		}
	}
}

// TestOff: with HOTGRAFT=off there would be no agent to wait for.
func TestOff(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.25\n",
		"main.go": "package main\n\nfunc main() { select {} }\n",
	})
	c := exec.Command(hgo(t), "run", "-go", goBin(), ".")
	c.Dir, c.Env = dir, append(env(), "HOTGRAFT=off")
	out, err := c.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "HOTGRAFT=off") {
		t.Errorf("%v\n%s\nwant an error that names HOTGRAFT=off", err, out)
	}
}
