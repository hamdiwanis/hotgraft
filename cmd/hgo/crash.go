package main

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// After a crash, hgo waits for the next save instead of ending with the
// program, if there is someone to save: at a terminal, or behind -json. In a
// script it ends with the exit code, as it does for any other end.
//
// Go ends a program that panics with exit status 2, which os.Exit(2) and a wrong
// flag give too, and hgo does not see what the program prints. The agent has the
// runtime write a crash to a file as well (agent/crash.go). It can't if the
// program crashes before the agent starts or has a crash output of its own;
// then hgo knows of no crash.

// crash is how a program crashed.
type crash struct {
	signal  string // SIGSEGV, if it was one
	message string // what the runtime said, without the goroutines
}

// newCrashFile makes the file for a program that is about to start. It returns
// "" if it can't: then no crash of it is known.
func newCrashFile() string {
	file := proto.CrashPath(os.Getpid())
	if os.WriteFile(file, nil, 0o600) != nil {
		return ""
	}
	return file
}

// crashSignals are the signals that end a program for what it did. The runtime
// prints most of them itself; C code can end without it.
var crashSignals = map[syscall.Signal]string{
	syscall.SIGSEGV: "SIGSEGV", syscall.SIGBUS: "SIGBUS", syscall.SIGFPE: "SIGFPE",
	syscall.SIGILL: "SIGILL", syscall.SIGABRT: "SIGABRT", syscall.SIGTRAP: "SIGTRAP",
}

var signalName = regexp.MustCompile(`(?m)^(?:\[signal )?(SIG[A-Z]+): `)

// isException reports whether a program on Windows with that exit code ended
// with an exception: an error (the first two bits) for which bit 28 is 0, as in
// every such code but not in that of os.Exit(-1). Ctrl-C is no crash.
func isException(code int) bool {
	return code>>28&0b1101 == 0b1100 && code != 0xC000013A
}

// readCrash returns how a program crashed that ended with err; nil if it did
// not, as far as can be known.
func readCrash(err error, file string) *crash {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return nil
	}
	signal, code := "", ee.ExitCode()
	ws, _ := ee.Sys().(syscall.WaitStatus)
	switch {
	case ws.Signaled():
		if signal = crashSignals[ws.Signal()]; signal == "" {
			return nil // someone ended it
		}
	case runtime.GOOS == "windows" && isException(code):
	case code != 2:
		return nil
	}
	var text []byte
	if f, err := os.Open(file); err == nil {
		defer f.Close()
		text, _ = io.ReadAll(io.LimitReader(f, 64<<10)) // there can be many goroutines
	}
	if len(text) == 0 {
		if code == 2 {
			return nil // an exit, or a crash that nobody wrote down
		}
		return &crash{signal, ee.Error()}
	}
	head, _, _ := strings.Cut(string(text), "\n\n")
	head, _, _ = strings.Cut(head, "\nPC=")
	if m := signalName.FindStringSubmatch(head); m != nil {
		signal = m[1]
	}
	head, _, _ = strings.Cut(head, "\n[signal ")
	switch {
	case signal == "SIGQUIT":
		return nil // someone wanted to see the goroutines
	case !strings.HasPrefix(head, "panic: ") && !strings.HasPrefix(head, "SIG") && !strings.HasPrefix(head, "Exception "):
		// The runtime prints what kind before it counts as crashing.
		head = "fatal error"
	}
	return &crash{signal, strings.TrimSpace(head)}
}

// ended reports whether the program has ended. The end of one that is crashing
// can take a while: ended waits for it, but not for long, since a debugger can
// hold the program. Then hgo goes on as if the program ran.
func (r *runner) ended() bool {
	select {
	case <-r.exited():
		return true
	default:
	}
	if r.app == nil || !r.app.crashing() {
		return false
	}
	select {
	case <-r.exited():
		return true
	case <-time.After(5 * time.Second):
		return false
	}
}

// crashing reports whether the runtime has begun to write down a crash.
func (p *process) crashing() bool {
	f, err := os.Open(p.crashFile) // on Windows, Stat can be behind
	if err != nil {
		return false
	}
	defer f.Close()
	n, _ := f.Read(make([]byte, 1))
	return n > 0
}

// crashed reports whether the program, which has ended, crashed and hgo goes on
// without it. It says so then.
func (r *runner) crashed() bool {
	if r.tests != nil {
		r.tests.exited(r)
		return true
	}
	c := r.app.crash
	if c == nil {
		return false
	}
	select {
	case sig := <-r.sigs:
		r.sigs <- sig
		return false // hgo ends too
	default:
	}
	r.app.cleanup()
	first, _, _ := strings.Cut(c.message, "\n")
	fail("program crashed: %s", first)
	emit("crashed", crashedEvent{c.signal, c.message})
	_ = r.app.exited()
	r.app = nil
	return true
}
