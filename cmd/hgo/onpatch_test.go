package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary be the command of -on-patch: with
// HGO_TEST_HOOK set to a folder it adds what it was told to the file runs
// there. While there is a file hold, it stays and lets the file alive grow. With
// HGO_TEST_PARENT it starts another one that does so, and waits for it.
func TestMain(m *testing.M) {
	if os.Getenv("HGO_TEST_KILLED") != "" {
		killedHgo()
	}
	dir := os.Getenv("HGO_TEST_HOOK")
	if dir == "" {
		os.Exit(m.Run())
	}
	if os.Getenv("HGO_TEST_PARENT") != "" {
		c := exec.Command(os.Args[0])
		c.Env = append(os.Environ(), "HGO_TEST_PARENT=")
		_ = c.Run()
		os.Exit(0)
	}
	add := func(name, text string) {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			os.Exit(9)
		}
		fmt.Fprint(f, text)
		f.Close()
	}
	add("runs", os.Getenv("HOTGRAFT_EVENT")+" "+os.Getenv("HOTGRAFT_PID")+" "+strings.ReplaceAll(os.Getenv("HOTGRAFT_FUNCS"), "\n", "|")+"\n")
	for exists(filepath.Join(dir, "hold")) {
		add("alive", ".")
		time.Sleep(5 * time.Millisecond)
	}
	if exists(filepath.Join(dir, "fail")) {
		os.Exit(3)
	}
	os.Exit(0)
}

func exists(path string) bool { _, err := os.Stat(path); return err == nil }

// testHook returns a hook that runs this test binary, with suffix after it in
// the command, and the folder it uses.
func testHook(t *testing.T, suffix string) (*hook, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HGO_TEST_HOOK", dir)
	h := newHook(`"` + os.Args[0] + `"` + suffix)
	t.Cleanup(h.stop)
	return h, dir
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for t0 := time.Now(); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Since(t0) > 20*time.Second {
			t.Fatalf("still not %s", what)
		}
	}
}

// Saves while the command runs are told to one more run.
func TestHook(t *testing.T) {
	h, dir := testHook(t, "")
	hold := filepath.Join(dir, "hold")
	runs := func() string { b, _ := os.ReadFile(filepath.Join(dir, "runs")); return string(b) }
	finish := func() {
		t.Helper()
		if err := <-h.finishes(); err != nil {
			t.Errorf("the command failed: %v", err)
		}
		h.finished(nil)
	}

	write(t, hold, "")
	h.live(change{pid: 1, funcs: []string{"main.b", "example.com/lib%2ev1.A", "main.b"}})
	waitUntil(t, "running", func() bool { return runs() != "" })
	h.live(change{pid: 1, funcs: []string{"main.c"}})
	h.live(change{pid: 1, funcs: []string{"main.F[go.shape.int,go.shape.struct { A int }]"}})
	if h.warned {
		t.Error("a warning at once")
	}
	h.started = h.started.Add(-time.Minute)
	h.live(change{pid: 1, funcs: []string{"main.a"}})
	if !h.warned {
		t.Error("no warning that the command takes long")
	}
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	finish()
	if h.running == nil {
		t.Fatal("the saves meanwhile were forgotten")
	}
	finish()
	want := "patched 1 example.com/lib.v1.A|main.b\npatched 1 main.F[go.shape.int,go.shape.struct { A int }]|main.a|main.c\n"
	if got := runs(); got != want || h.running != nil {
		t.Errorf("runs:\n%swant:\n%sstill running: %v", got, want, h.running != nil)
	}

	// What was patched before a restart is not in the new process.
	write(t, hold, "")
	h.live(change{pid: 1, funcs: []string{"main.a"}})
	h.live(change{pid: 1, funcs: []string{"main.b"}})
	h.live(change{pid: 2, restarted: true})
	h.live(change{pid: 2, funcs: []string{"main.c"}})
	if err := os.Remove(hold); err != nil {
		t.Fatal(err)
	}
	finish()
	finish()
	want += "patched 1 main.a\nrestarted 2 main.c\n"
	if got := runs(); got != want {
		t.Errorf("runs:\n%swant:\n%s", got, want)
	}

	write(t, filepath.Join(dir, "fail"), "")
	h.live(change{pid: 2})
	err := <-h.finishes()
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Errorf("a command that fails: %v, want exit status 3", err)
	}
	h.finished(err)

	// Without -on-patch.
	h = nil
	h.live(change{})
	h.stop()
	if h.finishes() != nil {
		t.Error("something to wait for without a command")
	}
}

// Nothing the command started is left when hgo stops: neither a process that
// its shell waits for nor one that it left in the background.
func TestHookStop(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows ends the command when hgo exits")
	}
	for _, suffix := range []string{"; true", " &"} {
		t.Run(suffix, func(t *testing.T) {
			h, dir := testHook(t, suffix)
			alive := func() int64 {
				if fi, err := os.Stat(filepath.Join(dir, "alive")); err == nil {
					return fi.Size()
				}
				return 0
			}
			write(t, filepath.Join(dir, "hold"), "")
			h.live(change{pid: 1})
			waitUntil(t, "running", func() bool { return alive() > 0 })
			if suffix == " &" {
				h.finished(<-h.finishes())
				if len(h.groups) != 1 {
					t.Fatalf("groups = %v, want that of the process in the background", h.groups)
				}
			}
			h.stop()
			size := alive()
			time.Sleep(100 * time.Millisecond)
			if now := alive(); now != size {
				t.Error("still running")
			}
		})
	}
}

func TestJoinNames(t *testing.T) {
	names := []string{"main.a", "main.b", "main.c"}
	for limit, want := range map[int]string{
		20: "main.a\nmain.b\nmain.c",
		19: "main.a\nmain.b\n...",
		17: "main.a\nmain.b\n...",
		16: "main.a\n...",
		5:  "...",
	} {
		got := joinNames(names, limit)
		if got != want || len(got) > limit {
			t.Errorf("joinNames(%d) = %q, want %q", limit, got, want)
		}
	}
	with := change{files: []string{"web/b.txt", "web/a.txt", "web/b.txt"}}.env()
	if !slices.Contains(with, "HOTGRAFT_FILES=web/a.txt\nweb/b.txt") {
		t.Errorf("env = %q", with)
	}
	env := change{restarted: true, pid: 7}.env()
	if want := []string{"HOTGRAFT_EVENT=restarted", "HOTGRAFT_PID=7", "HOTGRAFT_FUNCS=", "HOTGRAFT_VARS=", "HOTGRAFT_FILES="}; !slices.Equal(env, want) {
		t.Errorf("env = %q, want %q", env, want)
	}
}
