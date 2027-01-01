//go:build unix

package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
)

// process is a running program with a process group of its own.
type process struct {
	cmd    *exec.Cmd
	stdout chan string // its lines, unless nobody asked for them
	stderr chan string
	done   chan struct{}
	mu     sync.Mutex
	log    []string // the last lines of both
}

var (
	running   = map[*process]bool{}
	runningMu sync.Mutex
)

func killAll() {
	runningMu.Lock()
	defer runningMu.Unlock()
	for p := range running {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	}
}

// launch starts a program. With lines, what it prints has to be read from
// stdout and stderr.
func launch(dir string, env []string, lines bool, name string, args ...string) (*process, error) {
	p := &process{cmd: exec.Command(name, args...), done: make(chan struct{})}
	p.cmd.Dir = dir
	p.cmd.Env = append(os.Environ(), env...)
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A program that was killed can leave others with its output open.
	p.cmd.WaitDelay = time.Second
	stdout, stdoutW := io.Pipe()
	stderr, stderrW := io.Pipe()
	p.cmd.Stdout, p.cmd.Stderr = stdoutW, stderrW
	if lines {
		p.stdout, p.stderr = make(chan string, 1<<16), make(chan string, 1<<16)
	}
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	runningMu.Lock()
	running[p] = true
	runningMu.Unlock()
	var read sync.WaitGroup
	for _, s := range []struct {
		r io.Reader
		c chan string
	}{{stdout, p.stdout}, {stderr, p.stderr}} {
		read.Go(func() {
			r := bufio.NewReader(s.r)
			for {
				l, err := r.ReadString('\n')
				if l = strings.TrimRight(l, "\r\n"); l != "" {
					p.mu.Lock()
					p.log = append(p.log, l)
					if len(p.log) > 400 {
						p.log = append(p.log[:0], p.log[200:]...)
					}
					p.mu.Unlock()
					if s.c != nil {
						s.c <- l
					}
				}
				if err != nil {
					if s.c != nil {
						close(s.c)
					}
					return
				}
			}
		})
	}
	go func() {
		_ = p.cmd.Wait()
		stdoutW.Close()
		stderrW.Close()
		read.Wait()
		runningMu.Lock()
		delete(running, p)
		runningMu.Unlock()
		close(p.done)
	}()
	return p, nil
}

func (p *process) output() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return strings.Join(p.log, "\n")
}

// stop asks the program to end, and kills it if it doesn't.
func (p *process) stop() {
	if p == nil {
		return
	}
	go func() { // what it says until then
		for range p.stdout {
		}
	}()
	go func() {
		for range p.stderr {
		}
	}()
	_ = p.cmd.Process.Signal(syscall.SIGINT)
	select {
	case <-p.done:
	case <-time.After(8 * time.Second):
	}
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	<-p.done
}

// while stops p, but not the programs it started, during f: all files that f
// writes are one save.
func (p *process) while(f func() error) error {
	if err := p.cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		return err
	}
	err := f()
	return errors.Join(err, p.cmd.Process.Signal(syscall.SIGCONT))
}

// event is one of those that hgo run -json writes.
type event struct {
	Event     string
	Time      time.Time
	Functions []string
	Ms        float64 `json:"duration_ms"`
	Reasons   []string
	Startup   []string `json:"startup_only"`
	Message   string
	Code      int
}

// wait returns the next event with one of these names.
func (p *process) wait(limit time.Duration, names ...string) (event, error) {
	timeout := time.After(limit)
	for {
		select {
		case l, ok := <-p.stdout:
			if !ok {
				return event{}, fmt.Errorf("hgo ended:\n%s", tail(p.output(), 3000))
			}
			var e event
			if err := json.Unmarshal([]byte(l), &e); err != nil {
				return e, fmt.Errorf("hgo wrote %q: %w", l, err)
			}
			for _, n := range names {
				if e.Event == n {
					return e, nil
				}
			}
		case <-timeout:
			return event{}, fmt.Errorf("no %s within %v:\n%s", strings.Join(names, ", "), limit, tail(p.output(), 3000))
		}
	}
}
