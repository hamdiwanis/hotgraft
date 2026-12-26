//go:build !windows

package main

import (
	"bufio"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// killedHgo is what TestGuard kills: it starts programs as hgo does, tells their
// process ids and waits.
func killedHgo() {
	ids := func(pids ...int) {
		for _, pid := range pids {
			os.Stdout.WriteString(strconv.Itoa(pid) + "\n")
		}
	}
	start := func(script string, prepare ...func(*exec.Cmd)) *process {
		p, err := startProcess("sh", []string{"-c", script}, false, prepare...)
		if err != nil {
			os.Exit(9)
		}
		return p
	}
	quiet := func(c *exec.Cmd) { c.Stdout = nil } // or the pipe to the test would stay open
	done := start("exit 0", quiet)
	<-done.done
	polite := start(`trap 'echo asked >asked; exit 0' TERM; while :; do sleep 0.05; done`, quiet)
	stubborn := start(`trap '' TERM; while :; do sleep 0.05; done`, quiet)
	group := start("sleep 1000 & echo $! >child; wait", quiet, shield)
	for !strings.HasSuffix(read("child"), "\n") {
		time.Sleep(5 * time.Millisecond)
	}
	child, _ := strconv.Atoi(strings.TrimSpace(read("child")))
	// One that hgo let go of is not its business any more.
	other := start("sleep 1000", quiet, shield)
	release(other.cmd.Process.Pid)
	ids(guardPid(), other.cmd.Process.Pid, polite.cmd.Process.Pid, stubborn.cmd.Process.Pid, group.cmd.Process.Pid, child)
	select {}
}

func read(file string) string { b, _ := os.ReadFile(file); return string(b) }

// guardPid returns the process id of the guard: the child of this process that
// is a shell with the script.
func guardPid() int {
	out, _ := exec.Command("ps", "-A", "-o", "pid=,ppid=,args=").Output()
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) > 2 && f[1] == strconv.Itoa(os.Getpid()) && strings.Contains(line, "read -r line") {
			pid, _ := strconv.Atoi(f[0])
			return pid
		}
	}
	return 0
}

// If hgo is killed, what it started ends, and nothing else does.
func TestGuard(t *testing.T) {
	dir := t.TempDir()
	c := exec.Command(os.Args[0])
	c.Dir, c.Env = dir, append(os.Environ(), "HGO_TEST_KILLED=1")
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	var pids []int
	for sc := bufio.NewScanner(out); len(pids) < 6 && sc.Scan(); {
		pid, err := strconv.Atoi(sc.Text())
		if err != nil || pid <= 1 {
			t.Fatalf("process id %q", sc.Text())
		}
		pids = append(pids, pid)
	}
	if len(pids) < 6 {
		t.Fatalf("got only the process ids %v", pids)
	}
	guard, other, polite, stubborn := pids[0], pids[1], pids[2], pids[3]
	runs := func(pid int) bool { return syscall.Kill(pid, 0) == nil }
	defer func() {
		for _, pid := range pids[1:] {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	}()
	for _, pid := range pids {
		if !runs(pid) {
			t.Errorf("process %d of %v does not run", pid, pids)
		}
	}
	time.Sleep(100 * time.Millisecond) // for the traps

	// A signal for hgo's process group, as Ctrl-C is, is not for the guard.
	if pgid, err := syscall.Getpgid(guard); err != nil || pgid != guard {
		t.Errorf("the guard is in the process group %d, %v", pgid, err)
	}
	if err := c.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = c.Wait()
	waitUntil(t, "ended", func() bool { return !runs(polite) && !runs(pids[4]) && !runs(pids[5]) })
	if read(filepath.Join(dir, "asked")) == "" {
		t.Error("the program was not asked to exit")
	}
	if !runs(stubborn) {
		t.Error("a program that does not react to SIGTERM got no time")
	}
	waitUntil(t, "killed", func() bool { return !runs(stubborn) })
	waitUntil(t, "over", func() bool { return !runs(guard) })
	if !runs(other) {
		t.Error("a process that hgo had let go of was ended")
	}
}

// The guard knows what runs, and nothing that has ended.
func TestGuardList(t *testing.T) {
	has := func(arg string) bool {
		guard.Lock()
		defer guard.Unlock()
		return strings.Contains(" "+strings.Join(guard.all, " ")+" ", " "+arg+" ")
	}
	for _, tc := range []struct {
		sign    string
		prepare []func(*exec.Cmd)
	}{{"", nil}, {"-", []func(*exec.Cmd){shield}}} {
		p, err := startProcess("sleep", []string{"1000"}, false, tc.prepare...)
		if err != nil {
			t.Fatal(err)
		}
		arg := tc.sign + strconv.Itoa(p.cmd.Process.Pid)
		if !has(arg) {
			t.Errorf("the guard does not know %s", arg)
		}
		p.kill()
		if has(arg) {
			t.Errorf("the guard still has %s", arg)
		}
	}

	// A command that is over but left something behind stays.
	h, dir := testHook(t, " & exit 0")
	write(t, filepath.Join(dir, "hold"), "")
	h.live(change{pid: 1})
	arg := strconv.Itoa(-h.running.Process.Pid)
	h.finished(<-h.finishes())
	if !has(arg) {
		t.Errorf("the guard does not have %s, of a command in the background", arg)
	}
	if err := os.Remove(filepath.Join(dir, "hold")); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "over", func() bool { return !groupExists(h.groups[0]) })
	h.live(change{pid: 1})
	h.finished(<-h.finishes())
	if has(arg) {
		t.Errorf("the guard still has %s", arg)
	}
}
