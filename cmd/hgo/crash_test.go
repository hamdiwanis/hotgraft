package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// What the file has here is what Go writes there (1.25 to 1.28).
func TestReadCrash(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if _, err := proto.SocketDir(); err != nil {
		t.Fatal(err)
	}
	const trace = "\ngoroutine 1 [running]:\nmain.main()\n\t/app/main.go:4 +0x25\n"
	for _, tc := range []struct{ name, ends, file, want string }{
		{"panic", "exit 2", "panic: boom\n" + trace, "|panic: boom"},
		{"panic in a deferred function", "exit 2", "panic: a\nb\n\tpanic: c\n" + trace, "|panic: a\nb\n\tpanic: c"},
		{"nil dereference", "exit 2", "panic: runtime error: invalid memory address or nil pointer dereference\n[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x48a1b3]\n" + trace,
			"SIGSEGV|panic: runtime error: invalid memory address or nil pointer dereference"},
		{"signal", "exit 2", "SIGABRT: abort\nPC=0x46a2d1 m=0 sigcode=0\n" + trace, "SIGABRT|SIGABRT: abort"},
		{"exception", "exit 2", "Exception 0xc0000005 0x0 0x0 0x7ff8\nPC=0x7ff8\n" + trace, "|Exception 0xc0000005 0x0 0x0 0x7ff8"},
		{"fatal error", "exit 2", trace, "|fatal error"},
		{"fatal error in the runtime", "exit 2", "[signal SIGSEGV: segmentation violation code=0x1 addr=0x0 pc=0x48a1b3]\n\nruntime stack:\n", "SIGSEGV|fatal error"},
		{"GOTRACEBACK=crash", "kill -ABRT $$", "panic: boom\n" + trace, "SIGABRT|panic: boom"},
		{"C code", "kill -SEGV $$", "", "SIGSEGV|signal: segmentation fault"},
		{"SIGQUIT", "exit 2", "SIGQUIT: quit\nPC=0x46a2d1 m=0 sigcode=0\n" + trace, ""},
		{"wrong flag", "exit 2", "", ""},
		{"another status", "exit 3", "panic: boom\n" + trace, ""},
		{"no error", "exit 0", "", ""},
		{"killed", "kill -KILL $$", "", ""},
		{"asked to end", "kill -TERM $$", "", ""},
	} {
		text := filepath.Join(t.TempDir(), "text")
		if err := os.WriteFile(text, []byte(tc.file), 0o600); err != nil {
			t.Fatal(err)
		}
		p, err := startProcess("sh", []string{"-c", "ulimit -c 0; cat '" + text + "' >'" + proto.CrashPath(os.Getpid()) + "'; " + tc.ends}, true)
		if err != nil {
			t.Fatal(err)
		}
		<-p.done
		got := ""
		if p.crash != nil {
			// The system can write a core file whatever ulimit says, if it pipes
			// those to a program, as Ubuntu does.
			got = p.crash.signal + "|" + strings.TrimSuffix(p.crash.message, " (core dumped)")
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		p.cleanup()
		if _, err := os.Stat(p.crashFile); err == nil {
			t.Errorf("%s: the file is left", tc.name)
		}
	}
}

func TestIsTerminal(t *testing.T) {
	is := func(name string, want bool) {
		t.Helper()
		f, err := os.OpenFile(name, os.O_RDWR, 0)
		if err != nil {
			t.Skip(err)
		}
		defer f.Close()
		if got := isTerminal(f.Fd()); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
	is(os.DevNull, false)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if isTerminal(w.Fd()) {
		t.Error("a pipe is a terminal")
	}
	if runtime.GOOS == "linux" {
		is("/dev/ptmx", true)
	}
}

// A signal for hgo ends it, however the program ended.
func TestCrashedSignal(t *testing.T) {
	r := &runner{app: &process{crash: &crash{message: "panic: boom"}}, sigs: make(chan os.Signal, 2)}
	r.sigs <- os.Interrupt
	if out := stderr(t, func() {
		if r.crashed() || r.app == nil {
			t.Error("hgo goes on")
		}
	}); strings.Contains(out, "crashed") || len(r.sigs) != 1 {
		t.Errorf("printed %q, and %d signals are left", out, len(r.sigs))
	}
}
