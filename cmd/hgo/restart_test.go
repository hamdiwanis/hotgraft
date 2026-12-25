package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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
		{"the program crashes", "kill -SEGV $APP; sleep 0.5; exit 1", nil, time.Millisecond, "program crashed: signal: segmentation fault", "goes on", "building crashed exited error waiting"},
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
			app, err := startProcess("sleep", []string{"60"}, true)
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
		if before != nil && os.SameFile(fi, before) {
			t.Error("the old file was written over")
		}
		// Open, so that the system does not give its number to another file.
		if f, err := os.Open(to); err == nil && runtime.GOOS != "windows" {
			defer f.Close()
		}
		before = fi
	}
	_ = os.Remove(from)
	if err := install(from, to); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("without a new program: %v", err)
	}
}
