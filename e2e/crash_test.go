//go:build e2e

package e2e

import (
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// crashing returns a program that ends in several ways when it is asked to.
func crashing(value, decls string) map[string]string {
	return map[string]string{"main.go": serve("\t_ \"embed\"\n\t\"runtime/debug\"\n\t\"syscall\"", value+"+os.Getenv(\"AGAIN\")", `
//go:embed log.txt
var log string

func init() {
	on := func(path string, f func()) {
		http.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) { go f() })
	}
	on("/panic", func() { panic("boom") })
	on("/nil", func() { var room [32 << 10]byte; var p *int; *p = int(room[copy(room[:], log)]) })
	on("/write", func() { _ = os.WriteFile("log.txt", []byte("written"), 0o600); panic("boom") })
	on("/exit", func() { os.Exit(2) })
	on("/exec", func() {
		exe, _ := os.Executable()
		panic(syscall.Exec(exe, os.Args, append(os.Environ(), "AGAIN=again")))
	})
	http.HandleFunc("/own", func(w http.ResponseWriter, r *http.Request) {
		f, _ := os.Create("own.txt")
		fmt.Fprint(w, debug.SetCrashOutput(f, debug.CrashOptions{}))
	})
}
`+decls), "log.txt": "x"}
}

func startCrashing(t *testing.T, flags ...string) *Session {
	dir, addr := t.TempDir(), freeAddr(t)
	writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n"})
	writeFiles(t, dir, crashing(`"v1"`, ""))
	return StartFlags(t, dir, ".", addr, flags, addr)
}

// saveCrashing saves the program's code, and not the file that it embeds, which
// hgo could see first.
func saveCrashing(t *testing.T, s *Session, value, decls string) {
	t.Helper()
	save(t, s, map[string]string{"main.go": crashing(value, decls)["main.go"]})
}

// ends waits for the end of hgo and returns its exit code.
func (s *Session) ends(t *testing.T) int {
	t.Helper()
	if s.events != nil {
		go func() {
			for range s.events {
			}
		}()
	}
	for deadline := time.After(time.Minute); ; {
		select {
		case _, ok := <-s.lines:
			if ok {
				continue
			}
			s.stop()
			return s.cmd.ProcessState.ExitCode()
		case <-deadline:
			t.Fatalf("hgo still runs:\n%s", s.Log())
		}
	}
}

// TestCrash: after a crash hgo waits for the next save, and does not start the
// program again before.
func TestCrash(t *testing.T) {
	s := startCrashing(t, "-json")
	next := func(want ...string) (last event) {
		t.Helper()
		for _, w := range want {
			last = nextEvent(t, s, w)
		}
		return last
	}
	crashed := func(message, signal string) {
		t.Helper()
		if e := next("crashed"); e.Message != message || e.Signal != signal && runtime.GOOS != "windows" {
			t.Errorf("crashed: %q, %q; want %q, %q", e.Message, e.Signal, message, signal)
		}
		if e := next("exited"); e.Code == nil || *e.Code != 2 {
			t.Errorf("exited: %+v, want code 2", e)
		}
	}
	quiet := func() {
		t.Helper()
		next("waiting")
		select {
		case l := <-s.events:
			t.Fatalf("after the crash: %s\n%s", l, s.Log())
		case <-time.After(2 * time.Second):
		}
		if _, err := os.Stat(proto.CrashPath(s.cmd.Process.Pid)); err == nil {
			t.Error("the file with the crash is left")
		}
	}
	page := func(want string) {
		t.Helper()
		s.waitServing()
		if got := s.Body("/"); got != want+"\n" {
			t.Fatalf("the page is %q, want %q", got, want)
		}
	}
	next("building", "watching")

	s.Get("/panic")
	crashed("panic: boom", "")
	quiet()
	if log := s.Log(); !strings.Contains(log, "\nhgo ✗ program crashed: panic: boom\nhgo · waiting for the next save\n") {
		t.Errorf("hgo's messages:\n%s", log)
	}
	saveCrashing(t, s, `"v2"`, "")
	next("building", "watching")
	page("v2")

	again := ""
	if runtime.GOOS != "windows" {
		again = "again"
		s.Get("/exec") // the same process, with a new agent
		for deadline := time.Now().Add(30 * time.Second); s.Body("/") != "v2again\n" && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
	}
	page("v2" + again)
	saveCrashing(t, s, `"v3"`, "")
	next("patched")
	s.Get("/nil")
	crashed("panic: runtime error: invalid memory address or nil pointer dereference", "SIGSEGV")
	quiet()
	saveCrashing(t, s, `undefined+"v4"`, "")
	next("building", "compile_error")
	quiet()

	// It writes to what it embeds, but nobody saves that.
	saveCrashing(t, s, `"v5"`, `
func init() {
	_ = os.WriteFile("log.txt", fmt.Append(nil, os.Getpid()), 0o600)
	go panic("at once")
}
`)
	next("building", "watching", "warning")
	crashed("panic: at once", "")
	quiet()
	saveCrashing(t, s, `"v6"`, "var state struct{ A int }\n")
	next("building", "watching")
	page("v6")

	// While the next one is built.
	saveCrashing(t, s, `"v7"`, "var state struct{ B int }\n")
	next("restarting", "building")
	s.Get("/panic")
	crashed("panic: boom", "")
	next("watching")
	page("v7")
}

// TestCrashUnknown: hgo ends with the program if that did not crash, or if hgo
// can't know, and without -json and a terminal in any case.
func TestCrashUnknown(t *testing.T) {
	for _, tc := range []struct {
		name     string
		flags    []string
		own, end string
	}{
		{"no crash", []string{"-json"}, "", "/exit"},
		{"its own crash output", []string{"-json"}, "/own", "/panic"},
		{"in a script", nil, "", "/panic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startCrashing(t, tc.flags...)
			if tc.own != "" {
				if code, _, body := s.Get(tc.own); code != 200 || body != "<nil>" {
					t.Fatalf("%s: %d %s", tc.own, code, body)
				}
			}
			s.Get(tc.end) // the program can be gone before it answers
			if code := s.ends(t); code != 2 {
				t.Errorf("exit code %d, want 2", code)
			}
			if log := s.Log(); !strings.Contains(log, "hgo ✗ program exited: exit status 2") || strings.Contains(log, "crashed") {
				t.Errorf("hgo's messages:\n%s", log)
			}
			if _, err := os.Stat(proto.CrashPath(s.cmd.Process.Pid)); err == nil {
				t.Error("the file for a crash is left")
			}
		})
	}
}
