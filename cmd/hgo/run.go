package main

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// devFlags are required for patching: no inlining, and runtime linknames.
var devFlags = []string{"-gcflags=all=-l", "-ldflags=-checklinkname=0"}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	goBin := fs.String("go", "go", "go command used to build and patch")
	poll := fs.Duration("poll", 20*time.Millisecond, "how often to check files for changes")
	tags := fs.String("tags", "", "build tags, as for go build")
	ldflags := fs.String("ldflags", "", "linker flags, as for go build (e.g. -X main.version=dev)")
	race := fs.Bool("race", false, "not supported: race-instrumented code cannot be patched")
	_ = fs.Parse(args)
	if *race {
		return errors.New("-race is not supported: patches would not be race-instrumented; use go run -race for race testing")
	}
	if fs.NArg() < 1 {
		usage()
	}
	dir, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		return err
	}

	r := &runner{goBin: *goBin, dir: dir, args: fs.Args()[1:], opts: devOptions{Tags: *tags}, ldflags: *ldflags,
		bin: filepath.Join(os.TempDir(), fmt.Sprintf("hotgraft-app-%d%s", os.Getpid(), exeSuffix()))}
	defer os.Remove(r.bin)
	// Catch signals before starting the program: a program started while
	// hgo still ignores SIGINT (as a background job of a script does) would
	// inherit that and ignore Ctrl-C too.
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	if err := r.start(); err != nil {
		return err
	}
	defer r.cleanup()

	last := snapshots(r.dirs)
	tick := time.NewTicker(*poll)
	defer tick.Stop()
	for {
		select {
		case err := <-r.exited:
			return err
		case sig := <-sigs:
			return r.stop(sig, sigs)
		case <-tick.C:
		}
		cur := snapshots(r.dirs)
		if maps.Equal(cur, last) {
			continue
		}
		// Wait until the files stop changing: an editor (or a script) that
		// truncates and then writes would otherwise be seen mid-save.
		for {
			time.Sleep(*poll)
			next := snapshots(r.dirs)
			if maps.Equal(next, cur) {
				break
			}
			cur = next
		}
		var changed []string
		for _, d := range r.dirs {
			if cur[d] != last[d] {
				changed = append(changed, d)
			}
		}
		last = cur
		if err := r.patch(changed); err != nil {
			return err
		}
		// Compare the next round against what was just patched, not against
		// the files now: a save made while patching must not be lost. A
		// restart may have added packages; those start from their files now.
		for d, snap := range snapshots(r.dirs) {
			if _, ok := last[d]; !ok {
				last[d] = snap
			}
		}
	}
}

// patch patches the packages in dirs, or restarts the program if one of the
// changes cannot be patched.
func (r *runner) patch(dirs []string) error {
	t0 := time.Now()
	total, restart := 0, false
	for _, d := range dirs {
		funcs, err := r.sessions[d].patch(nil)
		switch {
		case errors.Is(err, errNeedsRestart):
			restart = true
		case errors.Is(err, errNoChange):
		case err != nil:
			fmt.Fprintln(os.Stderr, "hgo:", strings.TrimSpace(err.Error()))
			return nil
		default:
			total += len(funcs)
		}
		if restart {
			break
		}
	}
	switch {
	case restart:
		fmt.Fprintln(os.Stderr, "hgo: restarting (state is lost)")
		return r.restart()
	case total == 0:
		fmt.Fprintln(os.Stderr, "hgo: saved, no function bodies changed")
	default:
		fmt.Fprintf(os.Stderr, "hgo: %d function(s) live in %v\n", total, time.Since(t0).Round(time.Millisecond))
	}
	return nil
}

// runner owns the program being developed: it builds, starts and restarts it.
type runner struct {
	goBin, dir, bin string
	args            []string
	app             *exec.Cmd
	exited          chan error
	builder         *build.Builder
	dev             *devBuild
	opts            devOptions
	ldflags         string              // the user's, added to hgo's own
	dirs            []string            // the program's own packages, watched for edits
	sessions        map[string]*session // by package directory
}

func (r *runner) build() error {
	fmt.Fprintf(os.Stderr, "hgo: building %s\n", r.dir)
	flags := slices.Clone(devFlags)
	if r.ldflags != "" {
		for i, f := range flags {
			if strings.HasPrefix(f, "-ldflags=") {
				flags[i] = f + " " + r.ldflags
			}
		}
	}
	args := append(append(append([]string{"build"}, flags...), r.dev.Flags...), "-o", r.bin, ".")
	b := exec.Command(r.goBin, args...)
	b.Dir, b.Stdout, b.Stderr = r.dir, os.Stderr, os.Stderr
	b.Env = append(os.Environ(), r.dev.Env...)
	if err := b.Run(); err != nil {
		return fmt.Errorf("build failed: %w", err)
	}
	return nil
}

// start builds and starts the program, records the baseline object and waits
// for the agent.
func (r *runner) start() error {
	dev, err := prepareDevBuild(r.goBin, r.dir, r.opts)
	if err != nil {
		return err
	}
	r.dev = dev
	if err := r.build(); err != nil {
		return err
	}
	r.app = exec.Command(r.bin, r.args...)
	r.app.Stdin, r.app.Stdout, r.app.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := r.app.Start(); err != nil {
		return err
	}
	if err := bindToHgo(r.app.Process); err != nil {
		fmt.Fprintln(os.Stderr, "hgo: warning:", err)
	}
	exited := make(chan error, 1)
	r.exited = exited
	go func(c *exec.Cmd) { exited <- c.Wait() }(r.app)
	started := false
	defer func() {
		if !started { // do not leave the program running if hgo gives up
			_ = r.app.Process.Kill()
			<-exited
		}
	}()

	if r.builder == nil {
		r.builder = &build.Builder{Go: r.goBin, ListFlags: r.dev.Flags, Env: r.dev.Env}
	}
	dirs, err := localPackages(r.goBin, r.dir, r.dev.Flags, r.dev.Env)
	if err != nil {
		return err
	}
	r.dirs = dirs
	r.sessions = map[string]*session{}
	errs := make(chan error, len(dirs))
	var mu sync.Mutex
	for _, d := range dirs {
		go func() {
			s := &session{pid: r.app.Process.Pid, dir: d, builder: r.builder}
			s.base = s.basePath()
			err := s.baseline()
			mu.Lock()
			r.sessions[d] = s
			mu.Unlock()
			errs <- err
		}()
	}
	for range dirs {
		if err := <-errs; err != nil {
			return err
		}
	}
	if err := waitForAgent(r.app.Process.Pid, r.exited); err != nil {
		return err
	}
	started = true
	fmt.Fprintf(os.Stderr, "hgo: watching %s, %d package(s) (pid %d)\n", r.dir, len(r.dirs), r.app.Process.Pid)
	return nil
}

// stop passes sig on to the program and waits for it to exit. A second
// signal, or 5 seconds, kills it.
func (r *runner) stop(sig os.Signal, sigs <-chan os.Signal) error {
	_ = r.app.Process.Signal(sig)
	select {
	case err := <-r.exited:
		return err
	case <-sigs:
	case <-time.After(5 * time.Second):
		fmt.Fprintln(os.Stderr, "hgo: program did not exit, killing it")
	}
	_ = r.app.Process.Kill()
	return <-r.exited
}

// restart stops the program and starts a fresh build of it.
func (r *runner) restart() error {
	if err := r.app.Process.Signal(syscall.SIGTERM); err != nil {
		_ = r.app.Process.Kill() // Windows can't send SIGTERM
	}
	select {
	case <-r.exited:
	case <-time.After(3 * time.Second):
		_ = r.app.Process.Kill()
		<-r.exited
	}
	r.cleanup()
	return r.start()
}

func (r *runner) cleanup() {
	for _, s := range r.sessions {
		os.Remove(s.base)
	}
}

// localPackages returns the directories of the packages the program is built
// from that belong to its own module: the code a developer edits. hotgraft's
// agent and what it imports are left out.
func localPackages(goBin, dir string, flags, env []string) ([]string, error) {
	list := func(args ...string) ([]string, error) {
		c := exec.Command(goBin, append(append([]string{"list"}, flags...), args...)...)
		c.Env = append(os.Environ(), env...)
		c.Dir, c.Stderr = dir, os.Stderr
		out, err := c.Output()
		if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		return strings.Fields(string(out)), nil
	}
	own, err := list("-deps", "-f", "{{if and .Module .Module.Main}}{{.ImportPath}}={{.Dir}}{{end}}", ".")
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{}
	if agent, err := list("-deps", agentPkg); err == nil {
		for _, p := range agent {
			skip[p] = true
		}
	}
	var dirs []string
	for _, l := range own {
		if pkg, d, ok := strings.Cut(l, "="); ok && !skip[pkg] {
			dirs = append(dirs, d)
		}
	}
	return dirs, nil
}

const agentPkg = "github.com/hamdiwanis/hotgraft/agent"

// snapshots summarizes, per directory, the names, sizes and modification
// times of its .go files; any save changes it.
func snapshots(dirs []string) map[string]string {
	out := make(map[string]string, len(dirs))
	for _, dir := range dirs {
		ents, _ := os.ReadDir(dir)
		var sb strings.Builder
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			if fi, err := e.Info(); err == nil {
				fmt.Fprintf(&sb, "%s:%d:%d;", e.Name(), fi.Size(), fi.ModTime().UnixNano())
			}
		}
		out[dir] = sb.String()
	}
	return out
}

func waitForAgent(pid int, exited chan error) error {
	path := proto.SocketPath(pid)
	for i := 0; i < 200; i++ {
		if _, err := os.Lstat(path); err == nil { // Lstat: Windows can't Stat a socket
			return nil
		}
		select {
		case err := <-exited:
			return fmt.Errorf("program exited before the agent started: %v", err)
		case <-time.After(25 * time.Millisecond):
		}
	}
	return fmt.Errorf("no agent socket at %s: does the program import github.com/hamdiwanis/hotgraft/agent?", path)
}

// exeSuffix is ".exe" on Windows, where a program needs it to start.
func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}
