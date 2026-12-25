package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestWatcher(t *testing.T) {
	dir := t.TempDir()
	file := func(name string) string { return filepath.Join(dir, name) }
	write(t, file("a.go"), "package a\n")
	write(t, file("b.go"), "package a\n")
	var w watcher
	look := func() string { return w.snapshot([]string{dir})[dir] }
	last := look()
	// The folder's own time is old, as after a while of editing nothing:
	// then the watcher trusts it.
	age := func() {
		old := time.Now().Add(-time.Hour)
		if err := os.Chtimes(dir, old, old); err != nil {
			t.Fatal(err)
		}
		last = look()
	}
	age()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	later := time.Now()
	for _, tc := range []struct {
		name   string
		do     func()
		notice bool
	}{
		{"nothing", func() {}, false},
		{"write in place", func() { write(t, file("a.go"), "package a // x\n") }, true},
		{"same size, another time", func() { later = later.Add(time.Second); must(os.Chtimes(file("a.go"), later, later)) }, true},
		{"replace by renaming", func() { write(t, file("tmp"), "package a // xyz\n"); must(os.Rename(file("tmp"), file("a.go"))) }, true},
		{"new file", func() { write(t, file("c.go"), "package a\n") }, true},
		{"delete", func() { must(os.Remove(file("c.go"))) }, true},
		{"assembly", func() { write(t, file("a_arm64.s"), "// x\n") }, true},
		{"test file", func() { write(t, file("a_test.go"), "package a\n") }, false},
		{"Emacs lock and backup", func() { write(t, file(".#a.go"), "x"); write(t, file("a.go~"), "x") }, false},
		{"ignored by go build", func() { write(t, file("_a.go"), "x") }, false},
		{"other file", func() { write(t, file("notes.txt"), "x") }, false},
		{"folder with the name of a source file", func() { must(os.Mkdir(file("d.go"), 0o755)) }, false},
	} {
		tc.do()
		now := look()
		if (now != last) != tc.notice {
			t.Errorf("%s: noticed %v, want %v", tc.name, now != last, tc.notice)
		}
		age()
	}

	// A folder that goes away and comes back.
	must(os.RemoveAll(dir))
	if s := look(); s != "" {
		t.Errorf("without the folder: %q", s)
	}
	write(t, file("a.go"), "package a\n")
	if s := look(); s == "" {
		t.Error("the folder came back: not noticed")
	}
}

func TestSavedSince(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.go"), "package a\n")
	at := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(filepath.Join(dir, "a.go"), at, at); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "a_test.go"), "package a\n")
	if savedSince(dir, at.Add(time.Second)) {
		t.Error("nothing was saved since")
	}
	if !savedSince(dir, at) {
		t.Error("a save at that very time: not noticed")
	}
}

func TestInterval(t *testing.T) {
	w := watcher{cost: time.Millisecond}
	if d := w.interval(100 * time.Millisecond); d != 100*time.Millisecond {
		t.Errorf("a small program: %v, want the poll interval", d)
	}
	w.cost = 50 * time.Millisecond
	if d := w.interval(100 * time.Millisecond); d != time.Second {
		t.Errorf("a look that takes 50ms: %v, want 1s", d)
	} // The computer was suspended during the look.
	w.cost = 8 * time.Hour
	if d := w.interval(100 * time.Millisecond); d > 2*time.Second {
		t.Errorf("after a look of %v the next is in %v", w.cost, d)
	}

}

// A save is over when the files stay as they are, or after a while: something
// may write them all the time.
// Of thousands of embedded files, a look checks only some. When a save of Go
// code settles, hgo has to know of all that were saved with it.
func TestSettleEmbeds(t *testing.T) {
	dir := t.TempDir()
	emb := build.Embeds{Patterns: []string{"web"}}
	for i := range 3000 {
		f := fmt.Sprintf("web/%d.txt", i)
		write(t, filepath.Join(dir, filepath.FromSlash(f)), "x")
		emb.Files = append(emb.Files, f)
	}
	main := filepath.Join(dir, "main.go")
	write(t, main, "package main\n")
	age(t, dir)
	r := &runner{dirs: []string{dir}, poll: time.Millisecond}
	r.embeds.add(dir, emb, time.Now())
	r.embeds.remember()
	r.embeds.pkgs[dir].sums()
	r.seen = r.look()
	for i := range 5 {
		write(t, main, "package main\n"+strings.Repeat("\n", i+1))
		write(t, filepath.Join(dir, "web", fmt.Sprint(i*600, ".txt")), "changed")
		changed, _ := r.settle(r.look(), time.Hour)
		if !slices.Equal(changed, []string{dir}) {
			t.Errorf("changed: %v, want %v", changed, []string{dir})
		}
		r.embeds.compare()
		if why := r.embeds.why; len(why) != i+1 {
			t.Errorf("%d files saved, noticed: %v", i+1, why)
		}
	}
}

// A program that writes to a file it embeds and crashes then: that is no save,
// also if the program takes its time to end.
func TestSettleCrashing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if _, err := proto.SocketDir(); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		script string
		ended  bool
	}{
		"crashes": {"echo 'panic: boom' >> $CRASH; sleep 0.7; exit 2", true},
		"goes on": {"exec sleep 60", false},
	} {
		t.Setenv("CRASH", proto.CrashPath(os.Getpid()))
		app, err := startProcess("sh", []string{"-c", tc.script}, true)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(200 * time.Millisecond)
		r := &runner{poll: 20 * time.Millisecond, app: app}
		if _, ended := r.settle(r.look(), time.Second); ended != tc.ended {
			t.Errorf("%s: ended is %v", name, ended)
		}
		app.kill()
	}
}

func TestSettle(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	r := &runner{dirs: []string{a, b}, poll: 40 * time.Millisecond}
	n := 0
	saveA := func() {
		n++
		write(t, filepath.Join(a, "a.go"), "package a\n"+strings.Repeat("\n", n%1000))
	}
	saveA()
	write(t, filepath.Join(b, "b.go"), "package b\n")
	r.seen = r.watch.snapshot(r.dirs)
	for try := 1; ; try++ {
		var paused time.Duration // the longest time without a save
		stop, stopped := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(stopped)
			for last := time.Now(); ; {
				select {
				case <-stop:
					paused = max(paused, time.Since(last))
					return
				case <-time.After(time.Millisecond):
					saveA()
					paused, last = max(paused, time.Since(last)), time.Now()
				}
			}
		}()
		t0 := time.Now()
		if got, _ := r.settle(r.watch.snapshot(r.dirs), 300*time.Millisecond); !slices.Equal(got, []string{a}) {
			t.Errorf("changed: %v, want %v", got, []string{a})
		}
		d := time.Since(t0)
		close(stop)
		<-stopped
		if d >= 300*time.Millisecond {
			break
		}
		// A busy machine can keep the goroutine from saving. For settle that
		// is the end of a save.
		if paused < r.poll/2 || try == 50 {
			t.Fatalf("settled after %v while files changed, at least every %v", d, paused)
		}
	}
	saveA()
	if got, _ := r.settle(r.watch.snapshot(r.dirs), time.Hour); !slices.Equal(got, []string{a}) {
		t.Errorf("then changed: %v, want %v", got, []string{a})
	}
	if got, ended := r.settle(r.watch.snapshot(r.dirs), time.Hour); len(got) > 0 || ended {
		t.Errorf("changed again: %v, ended %v", got, ended)
	}

	// The save is still there to see after the program has ended.
	r.app = &process{done: make(chan struct{})}
	close(r.app.done)
	saveA()
	if got, ended := r.settle(r.watch.snapshot(r.dirs), time.Hour); len(got) > 0 || !ended {
		t.Errorf("without the program: changed %v, ended %v", got, ended)
	}
	if got := r.differing(r.watch.snapshot(r.dirs)); !slices.Equal(got, []string{a}) {
		t.Errorf("after the program ended: %v, want %v", got, []string{a})
	}
}
