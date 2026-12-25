//go:build e2e && !windows

package e2e

import (
	"syscall"
	"testing"
	"time"
)

// TestNoFiles saves while the program has no free file descriptors. The agent
// can't accept hgo's connection then, and has to once there are some again.
func TestNoFiles(t *testing.T) {
	const decls = `
func eat() string {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return err.Error()
	}
	lim.Cur = 64
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return err.Error()
	}
	var fs []*os.File
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			break
		}
		fs = append(fs, f)
	}
	time.AfterFunc(5*time.Second, func() {
		for _, f := range fs {
			f.Close()
		}
	})
	return "eaten"
}

func init() {
	http.HandleFunc("/eat", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, eat()) })
}
`
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.25\n",
		"main.go": serve("\t\"syscall\"\n\t\"time\"", `"v1"`, decls),
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	if got := s.Body("/eat"); got != "eaten" {
		t.Fatal(got)
	}
	s.Save([]Replace{{"main.go", `"v1"`, `"v2"`}}, false)
	if v, d := s.Verdict(); v != Patched {
		t.Fatalf("%s %s, want %s", v, d, Patched)
	}
	if got := s.Body("/"); got != "v2\n" {
		t.Errorf("got %q, want v2", got)
	}
}

// TestCrashWriting: a program writes to a file that it embeds and crashes, both
// before hgo looks again. That is not a save. One of Go code just before it is.
func TestCrashWriting(t *testing.T) {
	s := startCrashing(t, "-json")
	nextEvent(t, s, "building")
	nextEvent(t, s, "watching")
	crash := func(before func()) {
		t.Helper()
		if err := s.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
			t.Fatal(err)
		}
		before()
		s.Get("/write")
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
			if code, _, _ := s.Get("/"); code == 0 {
				break
			}
		}
		if err := s.cmd.Process.Signal(syscall.SIGCONT); err != nil {
			t.Fatal(err)
		}
		for _, e := range []string{"crashed", "exited", "waiting"} {
			nextEvent(t, s, e)
		}
	}
	crash(func() {})
	select {
	case l := <-s.events:
		t.Fatalf("after the crash: %s", l)
	case <-time.After(time.Second):
	}
	save(t, s, crashing(`"v2"`, ""))
	nextEvent(t, s, "building")
	nextEvent(t, s, "watching")
	s.waitServing()
	crash(func() { save(t, s, crashing(`"v3"`, "")) })
	nextEvent(t, s, "building")
	nextEvent(t, s, "watching")
	s.waitServing()
	if got := s.Body("/"); got != "v3\n" {
		t.Errorf("the page is %q, want v3", got)
	}
}

// TestExec: a program that replaces itself with exec keeps its process id but
// not its patches. hgo restarts it, and patches go on. Before the first patch
// there is nothing to lose.
func TestExec(t *testing.T) {
	const decls = `
func init() {
	http.HandleFunc("/exec", func(w http.ResponseWriter, r *http.Request) {
		exe, err := os.Executable()
		if err == nil {
			err = syscall.Exec(exe, os.Args, append(os.Environ(), "AGAIN="+again+"+"))
		}
		fmt.Fprint(w, err)
	})
}

var again = os.Getenv("AGAIN")
`
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.25\n",
		"main.go": serve("\t\"syscall\"", `"v1" + again`, decls),
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	reexec := func(want string) {
		t.Helper()
		s.Get("/exec")
		for deadline := time.Now().Add(30 * time.Second); s.Body("/") != want; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("after exec: %q, want %q", s.Body("/"), want)
			}
		}
	}
	edit := func(old, new string, want Verdict, page string) {
		t.Helper()
		s.Save([]Replace{{"main.go", old, new}}, false)
		if v, d := s.Verdict(); v != want || s.Body("/") != page {
			t.Fatalf("%s to %s: %s %s, %q; want %s and %q", old, new, v, d, s.Body("/"), want, page)
		}
	}
	reexec("v1+\n")
	edit(`"v1"`, `"v2"`, Patched, "v2+\n")

	s.Get("/exec")
	if v, d := s.Verdict(); v != Restart {
		t.Fatalf("exec after a patch: %s %s, want %s", v, d, Restart)
	}
	if got := s.Body("/"); got != "v2\n" {
		t.Errorf("after the restart: %q, want v2", got)
	}
	edit(`"v2"`, `"v3"`, Patched, "v3\n")
}
