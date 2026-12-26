package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"
)

// freshTests is hgo test -fresh: it runs go test, and again after each save.
// Nothing is patched, and nothing is left from an earlier run.
type freshTests struct {
	goBin string
	flags []string // for go test
	list  []string // those that go list needs to find the same files
	pkgs  []string
	rest  []string // after -args
	poll  time.Duration

	watch watcher
	listing
	seen  map[string]string // what look returned before the last run
	began time.Time         // when that was
	lists chan listing      // what find found since
}

// A listing is what the tests are made of.
type listing struct {
	dirs  []string // of the user's packages
	embed []string // the files that these embed
}

// listFlags are the flags of go build that say which files belong to a package.
var listFlags = []string{"asan", "mod", "modfile", "msan", "overlay", "race", "tags"}

func newFreshTests(goBin string, flags *buildFlags, test map[string]string, pkgs, rest []string, poll time.Duration) *freshTests {
	f := &freshTests{goBin: goBin, pkgs: pkgs, rest: rest, poll: poll}
	if flags.dir != "" { // the go command wants it first
		f.flags, f.list = []string{"-C=" + flags.dir}, []string{"-C=" + flags.dir}
	}
	if flags.debug {
		f.flags = append(f.flags, "-gcflags=all=-N -l")
	}
	for _, g := range flags.given {
		s := "-" + g.kind.name + "=" + g.value
		f.flags = append(f.flags, s)
		if slices.Contains(listFlags, g.kind.name) {
			f.list = append(f.list, s)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(test)) {
		f.flags = append(f.flags, "-"+name+"="+test[name])
	}
	return f
}

func (f *freshTests) run() error {
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	f.listing = f.find()
	for first := true; ; first = false {
		f.begin()
		f.lists = make(chan listing, 1)
		if !first { // the save may have brought another package
			go func(ch chan<- listing) { ch <- f.find() }(f.lists)
		}
		code, stopped := f.test(sigs)
		if stopped || code == 2 { // 2 is a mistake in the flags
			return exitCode(code)
		}
		idle("waiting for the next save")
		for !f.saved() {
			select {
			case <-sigs:
				if code == 0 {
					return nil
				}
				return exitCode(code)
			case l := <-f.lists:
				f.take(l)
			case <-time.After(f.watch.interval(f.poll)):
			}
		}
		// Until the files stop changing, as in hgo run.
		for cur := f.look(); ; {
			time.Sleep(f.poll)
			next := f.look()
			if maps.Equal(next, cur) {
				break
			}
			cur = next
		}
	}
}

// find finds the packages to watch. If it can't, it returns none: go test will
// say what is wrong.
func (f *freshTests) find() listing {
	args := slices.Concat([]string{"list"}, f.list, []string{"-e", "-test", "-deps", "-json=Dir,Module,EmbedFiles"}, f.pkgs)
	c := exec.Command(f.goBin, args...)
	c.Env = userEnv(c)
	out, err := c.Output()
	if err != nil && len(out) == 0 {
		return listing{}
	}
	dirs, embed := map[string]bool{}, map[string]bool{}
	for dec := json.NewDecoder(strings.NewReader(string(out))); ; {
		var p struct {
			Dir        string
			Module     *struct{ Main bool }
			EmbedFiles []string
		}
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return listing{}
		}
		if p.Module == nil || !p.Module.Main || p.Dir == "" {
			continue
		}
		dirs[p.Dir] = true
		for _, e := range p.EmbedFiles {
			embed[p.Dir+string(os.PathSeparator)+e] = true
		}
	}
	return listing{slices.Sorted(maps.Keys(dirs)), slices.Sorted(maps.Keys(embed))}
}

// begin is called before a run. The time that a file gets can be a few
// milliseconds old already.
func (f *freshTests) begin() {
	f.began = time.Now().Add(-10 * time.Millisecond)
	f.seen = f.look()
}

// saved reports whether something was saved since the last run began.
func (f *freshTests) saved() bool { return !maps.Equal(f.look(), f.seen) }

// take watches what find found during a run from now on. If something was saved
// meanwhile, the go command may have read half a file and left out a package:
// then those from before stay, with which hgo notices the save. The next run
// lists them again.
func (f *freshTests) take(l listing) {
	if len(l.dirs) == 0 || f.saved() {
		return
	}
	was := f.seen
	f.listing = l
	f.seen = f.look()
	for path := range f.seen {
		if state, ok := was[path]; ok {
			f.seen[path] = state
		} else if fi, err := os.Stat(path); err == nil && (fi.IsDir() && savedSince(path, f.began) || !fi.IsDir() && !fi.ModTime().Before(f.began)) {
			f.seen[path] = "older" // the run may have begun without it
		}
	}
}

func (f *freshTests) look() map[string]string {
	state := maps.Clone(f.watch.snapshot(f.dirs))
	for _, file := range f.embed {
		state[file] = ""
		if fi, err := os.Stat(file); err == nil {
			state[file] = fmt.Sprint(fi.Size(), fi.ModTime().UnixNano())
		}
	}
	return state
}

// test runs go test once, and returns its exit code, and whether a signal
// ended it.
func (f *freshTests) test(sigs <-chan os.Signal) (code int, stopped bool) {
	args := slices.Concat([]string{"test"}, f.flags, f.pkgs)
	if len(f.rest) > 0 {
		args = append(append(args, "-args"), f.rest...)
	}
	c := exec.Command(f.goBin, args...)
	c.Env, c.Stdout, c.Stderr = userEnv(c), os.Stdout, os.Stderr
	shield(c)
	if err := c.Start(); err != nil {
		failed(err)
		return 1, true
	}
	if err := bindToHgo(c.Process); err != nil {
		warn("%v", err)
	}
	done := make(chan error, 1)
	go func() {
		err := c.Wait()
		release(c.Process.Pid)
		done <- err
	}()
	var saved time.Time
	for {
		select {
		case err := <-done:
			if err == nil {
				return 0, stopped
			}
			return max(1, c.ProcessState.ExitCode()), stopped
		case sig := <-sigs:
			if stopped {
				sig = os.Kill // the second
			}
			stopped = true
			signalGroup(c.Process, sig)
		case l := <-f.lists:
			f.take(l)
		case <-time.After(f.watch.interval(f.poll)):
			switch {
			case stopped:
			case saved.IsZero():
				if f.saved() {
					saved = time.Now()
				}
			case time.Since(saved) > patience:
				restarting("ending the tests, which still run the code from before the save")
				signalGroup(c.Process, os.Kill)
				<-done
				return 1, false
			}
		}
	}
}
