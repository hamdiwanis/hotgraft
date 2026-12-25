package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// hgo restart asks an hgo run to build its program and start it again. Every
// hgo run listens for that on a socket of its own, in the private folder where
// the agents have theirs.

// control takes the requests of hgo restart. Without it, a nil one, there are none.
type control struct {
	ln      net.Listener
	dir     string        // of the package
	program atomic.Int64  // the process id of the program that runs, or ran last
	wake    chan struct{} // has something if there may be a request in asked
	mu      sync.Mutex
	asked   []chan string // where the requests wait for their answer: an error, or ""
}

// newControl makes hgo run reachable for hgo restart.
func newControl(dir string) *control {
	c := &control{dir: dir, wake: make(chan struct{}, 1)}
	var err error
	if c.ln, err = proto.Listen(proto.RunPath(os.Getpid())); err != nil {
		warn("hgo restart can't reach this hgo: %v", err)
		return nil
	}
	go proto.Serve(c.ln, c.answer)
	return c
}

func (c *control) close() {
	if c != nil {
		c.ln.Close()
	}
}

// answer answers one request, after the restart if it asks for one.
func (c *control) answer(req proto.RunRequest) proto.RunResponse {
	why := ""
	if req.Restart {
		done := make(chan string, 1)
		c.mu.Lock()
		c.asked = append(c.asked, done)
		c.mu.Unlock()
		select {
		case c.wake <- struct{}{}:
		default:
		}
		why = <-done
	}
	return proto.RunResponse{Dir: c.dir, Program: int(c.program.Load()), Error: why}
}

// requests returns a channel that has something if there may be a request.
func (c *control) requests() <-chan struct{} {
	if c == nil {
		return nil
	}
	return c.wake
}

// waiting reports whether there is a request.
func (c *control) waiting() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.asked) > 0
}

// started and failed answer all requests, also those that came meanwhile: they
// got what they asked for.
func (c *control) started(pid int) {
	if c != nil {
		c.program.Store(int64(pid))
		c.done("")
	}
}

func (c *control) failed(err error) {
	if c != nil {
		c.done(strings.TrimSpace(err.Error()))
	}
}

func (c *control) done(why string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, a := range c.asked {
		a <- why
	}
	c.asked = nil
}

const askedFor = "asked for with hgo restart"

// asked does what hgo restart asks for, unless that has been done meanwhile.
func (r *runner) asked() {
	if !r.control.waiting() {
		return
	}
	switch {
	case r.app == nil: // it crashed, or did not build
		if err := r.start(); err != nil {
			r.failed(err)
		}
	case r.why == nil:
		r.restartNow(askedFor)
	default: // the last build failed
		why := r.why
		if !slices.Contains(why, askedFor) {
			why = append(why, askedFor)
		}
		r.restart(why)
	}
}

func restartCmd(args []string) error {
	fs := flag.NewFlagSet("restart", flag.ExitOnError)
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), `Usage: hgo restart [DIR|PID]

Makes an hgo run build its program and start it again. DIR is the folder of the
program, or one above it (default "."). PID is the process id of the program, or
of hgo run.
`)
	}
	_ = fs.Parse(args)
	if fs.NArg() > 1 {
		usage()
	}
	if _, err := proto.SocketDir(); err != nil {
		return err
	}
	what := "."
	if fs.NArg() == 1 {
		what = fs.Arg(0)
	}
	all, silent := findRuns()
	run, err := choose(all, what)
	if err != nil {
		if len(silent) > 0 {
			err = fmt.Errorf("%w\nhgo with process id %s does not answer; is it stopped (Ctrl-Z)?", err, few(silent))
		}
		return err
	}
	step("restarting %s", relDir(run.Dir))
	resp, err := askRun(run.pid, proto.RunRequest{Restart: true}, 0)
	if err != nil {
		return errors.New("hgo run ended before the program was started again")
	}
	if resp.Error != "" {
		return errors.New(resp.Error + "\nhgo run shows more, and tries again with the next save")
	}
	ready("restarted %s · pid %d", relDir(resp.Dir), resp.Program)
	return nil
}

// hgoRun is an hgo run that answers.
type hgoRun struct {
	pid int
	proto.RunResponse
}

// findRuns returns the hgo run commands of this user, and the process ids of
// those that do not answer.
func findRuns() (runs []hgoRun, silent []string) {
	for _, pid := range proto.Runs() {
		resp, err := askRun(pid, proto.RunRequest{}, 2*time.Second)
		switch {
		case err == nil:
			runs = append(runs, hgoRun{pid, *resp})
		case errors.Is(err, os.ErrDeadlineExceeded):
			silent = append(silent, strconv.Itoa(pid))
		}
	}
	slices.SortFunc(runs, func(a, b hgoRun) int { return strings.Compare(a.Dir, b.Dir) })
	return runs, silent
}

// askRun sends req to the hgo run with the process id pid. If limit is 0 it
// waits as long as a build takes.
func askRun(pid int, req proto.RunRequest, limit time.Duration) (*proto.RunResponse, error) {
	c, err := net.DialTimeout("unix", proto.RunPath(pid), 2*time.Second)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	if limit > 0 {
		_ = c.SetDeadline(time.Now().Add(limit))
	}
	var resp proto.RunResponse
	if err := json.NewEncoder(c).Encode(req); err != nil {
		return nil, err
	}
	return &resp, json.NewDecoder(c).Decode(&resp)
}

// choose returns the one that what names: a process id, of hgo or of its
// program, or a folder. An hgo that runs the package in the folder comes before
// those that run one below it.
func choose(all []hgoRun, what string) (hgoRun, error) {
	var found []hgoRun
	if pid, err := strconv.Atoi(what); err == nil {
		for _, r := range all {
			if r.pid == pid || r.Program == pid && pid != 0 {
				return r, nil
			}
		}
		return hgoRun{}, others(all, "no hgo run has the process id %d, nor has its program; there is", pid)
	}
	dir, err := realDir(what)
	if err != nil {
		return hgoRun{}, err
	}
	for _, r := range all {
		if d, err := realDir(r.Dir); err == nil && d == dir {
			found = append(found, r)
		}
	}
	if len(found) == 0 {
		for _, r := range all {
			d, err := realDir(r.Dir)
			if err != nil {
				continue
			}
			if rel, err := filepath.Rel(dir, d); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				found = append(found, r)
			}
		}
	}
	switch len(found) {
	case 0:
		return hgoRun{}, others(all, "no hgo run for %s; there is", what)
	case 1:
		return found[0], nil
	}
	return hgoRun{}, others(found, "more than one hgo run for %s, say which", what)
}

// others is an error with the commands for the runs under it.
func others(runs []hgoRun, format string, args ...any) error {
	if len(runs) == 0 {
		return errors.New("nothing to restart: no hgo run is running")
	}
	msg := fmt.Sprintf(format, args...) + ":"
	for _, r := range runs {
		pid := r.pid
		if r.Program != 0 {
			pid = r.Program // which hgo run has printed
		}
		msg += fmt.Sprintf("\nhgo restart %-7d  %s", pid, relDir(r.Dir))
	}
	return errors.New(msg)
}

// realDir returns the absolute path of a folder, without symbolic links.
func realDir(dir string) (string, error) {
	if fi, err := os.Stat(dir); err != nil {
		return "", err
	} else if !fi.IsDir() {
		return "", fmt.Errorf("%s is not a folder", dir)
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}
