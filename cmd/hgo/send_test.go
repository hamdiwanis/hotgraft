package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// answerAs answers requests as an agent in this process would, and returns
// the process id to send them to.
func answerAs(t *testing.T, answer func(proto.Request) proto.Response) int {
	t.Helper()
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if _, err := proto.SocketDir(); err != nil {
		t.Fatal(err)
	}
	listen(t, os.Getpid(), answer)
	return os.Getpid()
}

// listen answers requests to process pid.
func listen(t *testing.T, pid int, answer func(proto.Request) proto.Response) {
	t.Helper()
	ln, err := net.Listen("unix", proto.SocketPath(pid))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				var req proto.Request
				if json.NewDecoder(c).Decode(&req) == nil {
					_ = json.NewEncoder(c).Encode(answer(req))
				}
			}()
		}
	}()
}

// A breakpoint in one package of a save is found before any of them is
// patched, and is no reason to restart.
func TestBreakpointRefused(t *testing.T) {
	var applied []string
	pid := answerAs(t, func(req proto.Request) (resp proto.Response) {
		for _, f := range req.Funcs {
			if f == "app/b.Broken" {
				return proto.Response{Error: "refused", Breakpoints: []string{f}}
			}
		}
		if !req.Check {
			applied = append(applied, req.PkgPath)
		}
		return proto.Response{OK: true, Instance: "x"}
	})
	s := &session{pid: pid, instance: new(string)}
	pkg := func(name, f string) (*compiled, *diff.Result) {
		return &compiled{s: s, res: &build.Result{PkgPath: name}}, &diff.Result{Changed: []string{name + "." + f}}
	}
	a, da := pkg("app/a", "F")
	b, db := pkg("app/b", "Broken")
	r := &runner{}
	err := r.checkBreakpoints([]*compiled{a, b}, []*diff.Result{da, db})
	var bp *breakpointError
	if !errors.As(err, &bp) || !slices.Equal(bp.funcs, db.Changed) || errors.Is(err, errNeedsRestart) {
		t.Errorf("got %v", err)
	}
	if len(applied) > 0 {
		t.Errorf("the check patched %v", applied)
	}
	if err := r.checkBreakpoints([]*compiled{a, a}, []*diff.Result{da, da}); err != nil {
		t.Errorf("without a breakpoint: %v", err)
	}
	if *s.instance != "" {
		t.Error("the check counts as a patch")
	}
	if _, err = s.send(request(b, db), ""); !errors.As(err, &bp) {
		t.Errorf("a refused patch: got %v", err)
	}

	// The program goes on, and nothing is live that -on-patch has to know.
	var written bytes.Buffer
	events = &eventLog{w: &written}
	defer func() { events = nil }()
	r.hook, r.pending = newHook("exit 0"), map[string]bool{"b": true}
	r.refused(err)
	if out := written.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, `"event":"refused","functions":["app/b.Broken"]`) {
		t.Errorf("events: %q", out)
	}
	if r.hook.running != nil || !r.pending["b"] {
		t.Error("the refused save counts as live")
	}
}
