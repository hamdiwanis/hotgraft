package main

import (
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// fakeAgent answers as the agent of this process, with the given instance,
// until the function it returns is called.
func fakeAgent(t *testing.T, instance string) (stop func()) {
	t.Helper()
	if _, err := proto.SocketDir(); err != nil {
		t.Fatal(err)
	}
	time.Sleep(50 * time.Millisecond) // so that the socket's time is another one
	ln, err := net.Listen("unix", proto.SocketPath(os.Getpid()))
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			var req proto.Request
			_ = json.NewDecoder(c).Decode(&req)
			_ = json.NewEncoder(c).Encode(proto.Response{OK: true, Instance: instance})
			c.Close()
		}
	}()
	return func() { ln.Close() } // removes the socket
}

func TestReplaced(t *testing.T) {
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}
	p := &process{cmd: &exec.Cmd{Process: self}}
	look := func(what string, want bool) {
		t.Helper()
		if got := p.replaced(); got != want {
			t.Errorf("%s: replaced = %v, want %v", what, got, want)
		}
	}
	stop := fakeAgent(t, "a")
	p.socket, _ = os.Lstat(proto.SocketPath(os.Getpid()))
	look("no patches", false)
	stop()
	stop = fakeAgent(t, "b")
	look("another program, but no patches", false)
	p.instance = "b" // it got one
	look("the same program", false)
	stop()
	look("no socket", false)
	stop = fakeAgent(t, "b")
	look("another socket of the same program", false)
	stop()
	stop = fakeAgent(t, "c")
	defer stop()
	look("another program", true)
}

// What hgo patch recorded for a process is not used for a later one with the
// same id.
func TestLoadInstance(t *testing.T) {
	defer fakeAgent(t, "now")()
	for _, tc := range []struct {
		saved string
		known bool
	}{{"now", true}, {"before", false}} {
		id := tc.saved
		s := &session{pid: os.Getpid(), instance: &id, base: filepath.Join(t.TempDir(), "base.o"), asm: "x", consts: diff.Constants{{Name: "A", Values: []string{"1"}}}}
		if err := os.WriteFile(s.base, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := s.save(); err != nil {
			t.Fatal(err)
		}
		s = &session{pid: s.pid, instance: new(string), base: s.base}
		s.load()
		_, err := os.Stat(s.base)
		if known := s.asm == "x" && len(s.consts) == 1 && *s.instance == tc.saved && err == nil; known != tc.known {
			t.Errorf("saved by %q: used %v, want %v (%+v, %v)", tc.saved, known, tc.known, s, err)
		}
	}
}
