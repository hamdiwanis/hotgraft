package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// traced starts a program that this process debugs, stopped at its first
// instruction. Only the test's own thread can let it go on.
func traced(t *testing.T) *process {
	t.Helper()
	runtime.LockOSThread()
	t.Cleanup(runtime.UnlockOSThread)
	p := &process{cmd: exec.Command("sleep", "60"), done: make(chan struct{})}
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
	if err := p.cmd.Start(); err != nil {
		t.Skip(err) // containers may not allow it
	}
	t.Cleanup(func() {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
	})
	return p
}

func TestDebugged(t *testing.T) {
	if pid := traced(t).cmd.Process.Pid; !debugged(pid) {
		t.Error("a process with a debugger is not recognised")
	}
	if debugged(os.Getpid()) {
		t.Error("this process has no debugger")
	}
	if debugged(1 << 30) {
		t.Error("there is no such process")
	}
}

// A debugger that has not noticed the end of the program yet must not hang hgo.
func TestKillTraced(t *testing.T) {
	short(t, &agentCheck, 10*time.Millisecond)
	p := traced(t)
	killed := make(chan struct{})
	go func() { p.kill(); close(killed) }()
	select {
	case <-killed:
	case <-time.After(10 * time.Second):
		t.Fatal("still waiting for the program to exit")
	}
	if err := p.exitError(); err != exitCode(137) {
		t.Errorf("got %v, want exit status 137", err)
	}
}

// hgo waits for a program that a debugger holds, and says so once. It gives up
// on one that is stuck.
func TestSendWaits(t *testing.T) {
	short(t, &agentCheck, 10*time.Millisecond)
	short(t, &agentTimeout, 100*time.Millisecond)
	free := make(chan struct{})
	hang := func(proto.Request) proto.Response { <-free; return proto.Response{OK: true} }
	pid := answerAs(t, hang)
	if _, err := send(pid, proto.Request{}, nil); err == nil {
		t.Error("no error from a stuck program")
	}

	pid = traced(t).cmd.Process.Pid
	listen(t, pid, hang)
	time.AfterFunc(500*time.Millisecond, func() { close(free) })
	var resp *proto.Response
	var err error
	var written bytes.Buffer
	events = &eventLog{w: &written}
	defer func() { events = nil }()
	out := stderr(t, func() { resp, err = send(pid, proto.Request{}, nil) })
	if err != nil || !resp.OK {
		t.Errorf("with a debugger attached: %v, %v", resp, err)
	}
	if want := "hgo › waiting for the debugger to continue the program\n"; out != want {
		t.Errorf("printed %q, want %q", out, want)
	}
	if out := written.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, `"event":"waiting_for_debugger"}`) {
		t.Errorf("events: %q", out)
	}
}

// While a debugger holds the program, hgo asks once whether it replaced itself
// and goes on, and hears the answer when the program does.
func TestReplacedHeld(t *testing.T) {
	short(t, &agentCheck, 10*time.Millisecond)
	short(t, &instanceTimeout, 100*time.Millisecond)
	answerAs(t, nil) // for its folder
	p := traced(t)
	p.instance = "before"
	free := make(chan struct{})
	var asked atomic.Int32
	listen(t, p.cmd.Process.Pid, func(proto.Request) proto.Response {
		asked.Add(1)
		<-free
		return proto.Response{OK: true, Instance: "now"}
	})
	out := stderr(t, func() {
		for range 10 {
			t0 := time.Now()
			if p.replaced() {
				t.Error("replaced, without an answer")
			}
			if took := time.Since(t0); took > 90*time.Millisecond {
				t.Errorf("hgo stood still for %s", took)
			}
			time.Sleep(50 * time.Millisecond) // together longer than the limit
		}
	})
	if n := asked.Load(); n != 1 || out != "" {
		t.Errorf("asked %d times, printed %q", n, out)
	}
	close(free)
	for t0 := time.Now(); !p.replaced(); time.Sleep(10 * time.Millisecond) {
		if time.Since(t0) > 10*time.Second {
			t.Fatal("the answer was lost")
		}
	}
}

// Ctrl-C ends the wait.
func TestSendInterrupted(t *testing.T) {
	free := make(chan struct{})
	defer close(free)
	pid := answerAs(t, func(proto.Request) proto.Response { <-free; return proto.Response{} })
	sigs := make(chan os.Signal, 1)
	sigs <- os.Interrupt
	var in interrupted
	if _, err := send(pid, proto.Request{}, sigs); !errors.As(err, &in) || in.sig != os.Interrupt {
		t.Errorf("got %v", err)
	}
}

func short(t *testing.T, d *time.Duration, to time.Duration) {
	old := *d
	*d = to
	t.Cleanup(func() { *d = old })
}

// stderr returns what f prints there.
func stderr(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	old := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = old }()
	f()
	out, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
