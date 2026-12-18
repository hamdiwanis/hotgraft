package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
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
	poll := fs.Duration("poll", 50*time.Millisecond, "how often to check files for changes")
	_ = fs.Parse(args)
	if fs.NArg() < 1 {
		usage()
	}
	dir, err := filepath.Abs(fs.Arg(0))
	if err != nil {
		return err
	}

	r := &runner{goBin: *goBin, dir: dir, args: fs.Args()[1:],
		bin: filepath.Join(os.TempDir(), fmt.Sprintf("hotgraft-app-%d", os.Getpid()))}
	defer os.Remove(r.bin)
	if err := r.start(); err != nil {
		return err
	}
	defer func() { os.Remove(r.s.base) }()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)

	last := snapshot(dir)
	tick := time.NewTicker(*poll)
	defer tick.Stop()
	for {
		select {
		case err := <-r.exited:
			return err
		case sig := <-sigs:
			_ = r.app.Process.Signal(sig)
			return <-r.exited
		case <-tick.C:
		}
		cur := snapshot(dir)
		if cur == last {
			continue
		}
		last = cur
		t0 := time.Now()
		funcs, err := r.s.patch(nil)
		switch {
		case errors.Is(err, errNeedsRestart):
			fmt.Fprintln(os.Stderr, "hotgraft: restarting (state is lost)")
			if err := r.restart(); err != nil {
				return err
			}
		case errors.Is(err, errNoChange):
			fmt.Fprintln(os.Stderr, "hotgraft: saved, no function bodies changed")
		case err != nil:
			fmt.Fprintln(os.Stderr, "hotgraft:", strings.TrimSpace(err.Error()))
		default:
			fmt.Fprintf(os.Stderr, "hotgraft: %d function(s) live in %v\n", len(funcs), time.Since(t0).Round(time.Millisecond))
		}
	}
}

// runner owns the program being developed: it builds, starts and restarts it.
type runner struct {
	goBin, dir, bin string
	args            []string
	app             *exec.Cmd
	exited          chan error
	s               *session
}

func (r *runner) build() error {
	fmt.Fprintf(os.Stderr, "hotgraft: building %s\n", r.dir)
	b := exec.Command(r.goBin, append(append([]string{"build"}, devFlags...), "-o", r.bin, ".")...)
	b.Dir, b.Stdout, b.Stderr = r.dir, os.Stderr, os.Stderr
	if err := b.Run(); err != nil {
		return fmt.Errorf("build failed: %w", err)
	}
	return nil
}

// start builds and starts the program, records the baseline object and waits
// for the agent.
func (r *runner) start() error {
	if err := r.build(); err != nil {
		return err
	}
	r.app = exec.Command(r.bin, r.args...)
	r.app.Stdin, r.app.Stdout, r.app.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := r.app.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	r.exited = exited
	go func(c *exec.Cmd) { exited <- c.Wait() }(r.app)

	r.s = &session{pid: r.app.Process.Pid, dir: r.dir, builder: &build.Builder{Go: r.goBin}}
	r.s.base = r.s.basePath()
	if err := r.s.baseline(); err != nil {
		return err
	}
	if err := waitForAgent(r.app.Process.Pid, r.exited); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "hotgraft: watching %s (pid %d)\n", r.dir, r.app.Process.Pid)
	return nil
}

// restart stops the program and starts a fresh build of it.
func (r *runner) restart() error {
	_ = r.app.Process.Signal(syscall.SIGTERM)
	select {
	case <-r.exited:
	case <-time.After(3 * time.Second):
		_ = r.app.Process.Kill()
		<-r.exited
	}
	os.Remove(r.s.base)
	return r.start()
}

// snapshot summarizes the names, sizes and modification times of the .go
// files in dir; any save changes it.
func snapshot(dir string) string {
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
	return sb.String()
}

func waitForAgent(pid int, exited chan error) error {
	path := proto.SocketPath(pid)
	for i := 0; i < 200; i++ {
		if _, err := os.Stat(path); err == nil {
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
