package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// The build of a restart ends as the program does: hgo has to say that it
// exited, not that it goes on. A signal can end both, and the program's exit is
// not known at once.
func TestRestartEnded(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	// hgo knows of the end a moment after it.
	const crash = "kill -SEGV $APP; while kill -0 $APP 2>/dev/null; do sleep 0.01; done; sleep 0.2; "
	var written bytes.Buffer
	events = &eventLog{w: &written}
	defer func() { events = nil }()
	for _, tc := range []struct {
		name, goCmd string
		sig         os.Signal
		moment      time.Duration
		want, not   string // in the messages
		events      string
	}{
		{"the build fails", "exit 1", nil, time.Millisecond, "the old program goes on", "exited", "building error"},
		{"the program ends just after it", "(sleep 0.05; kill -KILL $APP) >/dev/null 2>&1 & exit 1", nil, 20 * time.Second, "build failed", "goes on", "building error"},
		{"the program ends", "kill -KILL $APP; exec sleep 60", nil, time.Millisecond, "building", "goes on", "building"},
		{"Ctrl-C", "exit 1", os.Interrupt, 20 * time.Second, "building", "failed", "building"},
		{"the program crashes", crash + "exit 1", nil, time.Millisecond, "program crashed: signal: segmentation fault", "goes on", "building crashed exited error waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			short(t, &moment, tc.moment)
			written.Reset()
			dir := t.TempDir()
			script := filepath.Join(dir, "go")
			if err := os.WriteFile(script, []byte("#!/bin/sh\n"+tc.goCmd+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("XDG_RUNTIME_DIR", dir)
			if _, err := proto.SocketDir(); err != nil {
				t.Fatal(err)
			}
			// Not just sleep: if that is written in Rust, as in Ubuntu 26.04, it
			// catches SIGSEGV.
			app, err := startProcess("sh", []string{"-c", "while :; do sleep 0.1; done"}, true)
			if err != nil {
				t.Fatal(err)
			}
			defer app.kill()
			t.Setenv("APP", strconv.Itoa(app.cmd.Process.Pid))
			r := &runner{goBin: script, dir: dir, tmp: dir, dev: &devBuild{}, flags: &buildFlags{}, app: app, sigs: make(chan os.Signal, 2)}
			t0 := time.Now()
			out := stderr(t, func() {
				err := r.build(filepath.Join(dir, "out"))
				if tc.sig != nil {
					time.AfterFunc(50*time.Millisecond, func() { r.sigs <- tc.sig })
				}
				r.failed(err)
			})
			if took := time.Since(t0); took > 15*time.Second {
				t.Errorf("hgo waited %s", took)
			}
			if !strings.Contains(out, tc.want) || strings.Contains(out, tc.not) {
				t.Errorf("printed %q, want %q in it, and not %q", out, tc.want, tc.not)
			}
			var got []string
			for _, m := range regexp.MustCompile(`"event":"(\w+)"`).FindAllStringSubmatch(written.String(), -1) {
				got = append(got, m[1])
			}
			if got := strings.Join(got, " "); got != tc.events {
				t.Errorf("events %s, want %s", got, tc.events)
			}
			if tc.sig != nil && len(r.sigs) != 1 {
				t.Error("the main loop does not get the signal")
			}
		})
	}
}

func TestInstall(t *testing.T) {
	t.Run("same disk", func(t *testing.T) { testInstall(t, t.TempDir()) })
	t.Run("another disk", func(t *testing.T) { // as for -o, if the temporary folder is in memory
		dir, err := os.MkdirTemp("/dev/shm", "hgo-")
		if err != nil {
			t.Skip(err)
		}
		defer os.RemoveAll(dir)
		probe := filepath.Join(t.TempDir(), "probe")
		if err := os.WriteFile(probe, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if os.Rename(probe, filepath.Join(dir, "probe")) == nil {
			t.Skip("the same disk")
		}
		testInstall(t, dir)
	})
}

func testInstall(t *testing.T, dir string) {
	from, to := filepath.Join(t.TempDir(), "next"), filepath.Join(dir, "prog")
	var before os.FileInfo
	for _, data := range []string{"first", "second"} { // the second replaces a file
		if err := os.WriteFile(from, []byte(data), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := install(from, to); err != nil {
			t.Fatal(err)
		}
		got, _ := os.ReadFile(to)
		if ents, _ := os.ReadDir(dir); string(got) != data || len(ents) != 1 {
			t.Errorf("the program is %q, want %q; %d files, want 1", got, data, len(ents))
		}
		fi, err := os.Stat(to)
		if err != nil || runtime.GOOS != "windows" && fi.Mode()&0o100 == 0 {
			t.Errorf("%v, %v: want a program", fi, err)
		}
		_ = os.SameFile(fi, fi) // Windows looks up a file's number only when asked
		if before != nil && os.SameFile(fi, before) {
			t.Error("the old file was written over")
		}
		// Open, so that the system does not give its number to another file.
		// On Windows an open file can't be replaced, and keeps nothing here.
		if runtime.GOOS != "windows" {
			if f, err := os.Open(to); err == nil {
				defer f.Close()
			}
		}
		before = fi
	}
	_ = os.Remove(from)
	if err := install(from, to); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without a new program: %v", err)
	}
}

// hgo restart finds the hgo run that is meant, or says how to name each.
func TestChoose(t *testing.T) {
	top := t.TempDir()
	in := func(dir string) string { return filepath.Join(top, filepath.FromSlash(dir)) }
	for _, d := range []string{"shop/cmd/server", "shop/cmd/worker", "blog/assets", "shopping"} {
		if err := os.MkdirAll(in(d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(pid int, dir string, program int) hgoRun {
		return hgoRun{pid, proto.RunResponse{Dir: in(dir), Program: program}}
	}
	server, worker := run(10, "shop/cmd/server", 11), run(20, "shop/cmd/worker", 21)
	blog, shopping := run(30, "blog", 0), run(40, "shopping", 41)
	all := []hgoRun{blog, server, worker, shopping}
	t.Chdir(in("shop"))
	for _, tc := range []struct {
		all  []hgoRun
		what string
		want hgoRun
		err  string
	}{
		{all, "cmd/server", server, ""},
		{all, in("blog"), blog, ""},
		{all, "20", worker, ""},
		{all, "21", worker, ""},
		{all, "0", hgoRun{}, "process id 0"},
		{[]hgoRun{blog, server, shopping}, ".", server, ""},
		{append(all, run(50, "shop", 51)), ".", run(50, "shop", 51), ""},
		{all, ".", hgoRun{}, "more than one hgo run for ., say which:\n" +
			"hgo restart 11       ." + string(filepath.Separator) + filepath.FromSlash("cmd/server") + "\n" +
			"hgo restart 21       ." + string(filepath.Separator) + filepath.FromSlash("cmd/worker")},
		{append(all, server), "cmd/server", hgoRun{}, "say which"},
		{[]hgoRun{blog}, ".", hgoRun{}, "no hgo run for .; there is:\nhgo restart 30       " + in("blog")},
		{all, in("blog/assets"), hgoRun{}, "no hgo run for"},
		{nil, ".", hgoRun{}, "no hgo run is running"},
		{all, "nothing", hgoRun{}, "nothing"},
		{all, "99", hgoRun{}, "process id 99"},
	} {
		got, err := choose(tc.all, tc.what)
		if got != tc.want || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("choose %s: %+v, %v; want %+v, %q", tc.what, got, err, tc.want, tc.err)
		}
	}
}

// Requests wait until the program was started, or could not be, whatever that
// was for. An hgo run that ends answers none.
func TestControl(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if _, err := proto.SocketDir(); err != nil {
		t.Fatal(err)
	}
	c := newControl("/app")
	if c == nil {
		t.Fatal("no socket")
	}
	defer c.close()
	if got := proto.Runs(); !slices.Equal(got, []int{os.Getpid()}) {
		t.Errorf("Runs: %v", got)
	}
	type answer struct {
		resp *proto.RunResponse
		err  error
	}
	ask := func(n int) chan answer {
		t.Helper()
		out := make(chan answer, n)
		for range n {
			go func() {
				resp, err := askRun(os.Getpid(), proto.RunRequest{Restart: true}, time.Minute)
				out <- answer{resp, err}
			}()
		}
		for deadline := time.Now().Add(time.Minute); ; time.Sleep(time.Millisecond) {
			c.mu.Lock()
			came := len(c.asked)
			c.mu.Unlock()
			if came == n {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d requests, want %d", came, n)
			}
		}
		select {
		case <-c.requests():
		default:
			t.Error("the main loop is not told")
		}
		return out
	}
	check := func(what string, got chan answer, n int, want proto.RunResponse) {
		t.Helper()
		for range n {
			if a := <-got; a.err != nil || *a.resp != want {
				t.Errorf("%s: %+v, %v; want %+v", what, a.resp, a.err, want)
			}
		}
		if c.waiting() {
			t.Errorf("%s: requests are left", what)
		}
	}

	runs, silent := findRuns()
	if want := (hgoRun{os.Getpid(), proto.RunResponse{Dir: "/app"}}); !slices.Equal(runs, []hgoRun{want}) || len(silent) > 0 {
		t.Errorf("before the first start: %+v, %v", runs, silent)
	}
	got := ask(2)
	c.started(7)
	check("started", got, 2, proto.RunResponse{Dir: "/app", Program: 7})
	got = ask(1)
	c.failed(errors.New("build failed\n"))
	check("failed", got, 1, proto.RunResponse{Dir: "/app", Program: 7, Error: "build failed"})

	c.close()
	if runs, silent := findRuns(); len(runs)+len(silent) > 0 {
		t.Errorf("after the end: %+v, %v", runs, silent)
	}
	var none *control // where there is no socket
	none.started(1)
	none.failed(errors.New("no"))
	none.close()
	if none.requests() != nil {
		t.Error("requests without a socket")
	}
}
