package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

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

// A connection that ends without an answer, before or after the request was
// written, is one that the agent never had: hgo asks again. If the program is
// gone, the first reason counts.
func TestAskDropped(t *testing.T) {
	short(t, &agentRetry, time.Millisecond)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if _, err := proto.SocketDir(); err != nil {
		t.Fatal(err)
	}
	pid := os.Getpid()
	big := proto.Request{Find: slices.Repeat([]string{strings.Repeat("x", 1<<10)}, 4<<10)}
	for name, req := range map[string]proto.Request{"small": {}, "more than a socket holds": big} {
		for _, back := range []bool{true, false} {
			ln, err := net.Listen("unix", proto.SocketPath(pid))
			if err != nil {
				t.Fatal(err)
			}
			asked := make(chan int, 1)
			go func() {
				for range 3 {
					if c, err := ln.Accept(); err == nil {
						c.Close()
					}
				}
				n := 0
				if back {
					if c, err := ln.Accept(); err == nil {
						proto.Answer(c, func(proto.Request) proto.Response { n++; return proto.Response{OK: true, Instance: "x"} })
					}
				}
				ln.Close()
				asked <- n
			}()
			resp, err := ask(pid, req, time.Minute, nil, nil)
			if n := <-asked; back && (err != nil || resp.Instance != "x" || n != 1) {
				t.Errorf("%s: %+v, %v after %d requests, want an answer after one", name, resp, err, n)
			}
			if !back && (err == nil || strings.Contains(err.Error(), "connect to agent")) {
				t.Errorf("%s: %+v, %v without a program, want why the connection ended", name, resp, err)
			}
		}
	}
}

// All packages of a save go to the agent in one request. If it refuses that
// for a breakpoint, nothing is patched, which is no reason to restart.
func TestApplySave(t *testing.T) {
	var got []proto.Request
	answer := proto.Response{Error: "refused", Breakpoints: []string{"app/b.Broken"}}
	pid := answerAs(t, func(req proto.Request) proto.Response {
		got = append(got, req)
		return answer
	})
	dir, instance := t.TempDir(), ""
	builder := &build.Builder{Flags: build.Flags{LinkVars: []string{"main.version"}}}
	pkg := func(name string, d diff.Result, init ...string) edit {
		obj := filepath.Join(dir, path.Base(name)+".o")
		if err := os.WriteFile(obj, []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
		s := &session{pid: pid, instance: &instance, builder: builder, base: obj + ".base"}
		return edit{&compiled{s: s, res: &build.Result{PkgPath: name, ImportPath: name, Object: obj}, init: init}, &d}
	}
	limit := diff.Value{Value: proto.Value{Name: "app/a.limit", Old: []proto.Block{{Data: make([]byte, 8)}}}}
	a, b := pkg("app/a", diff.Result{Changed: []string{"app/a.F", "gen.G[int]"}, Values: []diff.Value{limit}}), pkg("app/b", diff.Result{Changed: []string{"app/b.Broken", "gen.G[int]"}}, "driver", "known")
	same, more, added := pkg("app/same", diff.Result{}), pkg("app/more", diff.Result{Added: []string{"app/more.F"}}), pkg("app/new", diff.Result{})
	added.c.s.added = true
	edits := []edit{added, same, more, a, b}
	_, _, _, err := apply(edits, []string{"app/a", "app/b", "main"}, nil, nil, nil)
	var bp *breakpointError
	if !errors.As(err, &bp) || !slices.Equal(bp.funcs, answer.Breakpoints) || errors.Is(err, errNeedsRestart) {
		t.Errorf("got %v", err)
	}
	if a.c.s.importPath != "" || b.c.s.importPath != "" || instance != "" {
		t.Error("the refused save counts as running")
	}

	// The program goes on, and nothing is live that -on-patch has to know.
	var written bytes.Buffer
	events = &eventLog{w: &written}
	defer func() { events = nil }()
	r := &runner{hook: newHook("exit 0"), pending: map[string]bool{"b": true}}
	r.refused(err)
	if out := written.String(); strings.Count(out, "\n") != 1 || !strings.Contains(out, `"event":"refused","functions":["app/b.Broken"]`) {
		t.Errorf("events: %q", out)
	}
	if r.hook.running != nil || !r.pending["b"] {
		t.Error("the refused save counts as live")
	}

	// An agent that doesn't know Values says nothing of them.
	answer = proto.Response{OK: true, Instance: "x", Inited: []string{"driver"}}
	if _, _, _, err := apply(edits, []string{"app/a", "app/b", "main"}, nil, nil, nil); !errors.Is(err, errNeedsRestart) || !strings.Contains(err.Error(), "older version") || a.c.s.importPath != "" || instance != "" {
		t.Errorf("with an old agent: %v", err)
	}
	got = got[:1]

	answer.Values, answer.Main = 1, []proto.Frame{{Func: "main.main", Offset: 7}}
	a.c.s.links = &diff.Links{}
	patched, vars, at, err := apply(edits, []string{"app/a", "app/b", "main"}, nil, nil, nil)
	if want := []string{"app/a.F", "app/b.Broken", "gen.G[int]"}; err != nil || !slices.Equal(patched, want) || !slices.Equal(vars, []string{"app/a.limit"}) {
		t.Errorf("patched %q and %q, %v, want %q and app/a.limit", patched, vars, err, want)
	}
	if !slices.Equal(at, answer.Main) || a.c.s.links != nil {
		t.Errorf("main was in %+v, want %+v; links of the old object: %v", at, answer.Main, a.c.s.links != nil)
	}
	obj := func(e edit) string { return e.c.res.Object }
	want := proto.Request{
		Packages: []proto.Package{
			{Object: obj(more), PkgPath: "app/more"},
			{Object: obj(a), PkgPath: "app/a", Funcs: a.d.Changed, Values: []proto.Value{limit.Value}},
			{Object: obj(b), PkgPath: "app/b", Funcs: b.d.Changed, Init: []string{"driver", "known"}},
		},
		Archives:    []proto.Archive{{Path: obj(added), PkgPath: "app/new"}},
		Affected:    []string{"app/a", "app/b", "main"},
		Patched:     []string{"app/a.F", "app/b.Broken", "gen.G[int]"},
		PatchedVars: []string{"app/a.limit"},
		Linked:      builder.Flags.LinkVars,
		Main:        true,
	}
	if len(got) != 2 || !reflect.DeepEqual(got[0], want) || !reflect.DeepEqual(got[1], want) {
		t.Errorf("requests:\n%+v\nwant twice\n%+v", got, want)
	}
	for _, e := range edits {
		if data, _ := os.ReadFile(e.c.s.base); string(data) != e.c.res.PkgPath {
			t.Errorf("%s: its object is not what counts as running", e.c.res.PkgPath)
		}
	}

	// One package goes in the fields that older agents know, and a save that
	// changes nothing is not sent at all.
	got = nil
	b.c.init = []string{"driver", "known"}
	only := pkg("app/only", diff.Result{}, "driver", "known")
	if patched, _, _, err := apply([]edit{same, only}, nil, nil, nil, nil); err != nil || !slices.Equal(patched, []string{"driver.init"}) {
		t.Errorf("patched %q, %v", patched, err)
	}
	if patched, _, _, err := apply([]edit{same, more}, nil, nil, nil, nil); err != nil || patched != nil {
		t.Errorf("without a change: patched %q, %v", patched, err)
	}
	if want := (proto.Request{Object: obj(only), PkgPath: "app/only", Init: []string{"driver", "known"}, Patched: []string{"driver.init", "known.init"}, Linked: builder.Flags.LinkVars, Main: true, Instance: "x"}); len(got) != 1 || !reflect.DeepEqual(got[0], want) {
		t.Errorf("requests:\n%+v\nwant\n%+v", got, want)
	}
}
