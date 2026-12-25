package main

import (
	"os"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A program can replace itself with exec, to load its configuration again for
// example. It has the same process id then, and its new agent listens at the
// same path, but it runs the code it was built from, without the patches. The
// agent refuses a patch that is meant for the program before
// (proto.Request.Instance). That is all it takes to never mix them up; replaced
// is there to notice without waiting for the next save.

// answer is what the agent at socket said.
type answer struct {
	socket   os.FileInfo
	instance string
	err      error
}

// replaced reports whether the program replaced itself and lost patches. One
// that has none yet can do so: it runs the same code again.
//
// Only one question to the agent is open at a time. A program that a debugger
// holds answers when it goes on, and until then hgo has other things to do.
func (p *process) replaced() bool {
	if p.instance == "" {
		return false
	}
	pid := p.cmd.Process.Pid
	var wait time.Duration
	if p.asked == nil {
		fi, err := os.Lstat(proto.SocketPath(pid))
		if err != nil || p.socket != nil && os.SameFile(fi, p.socket) && fi.ModTime().Equal(p.socket.ModTime()) {
			return false
		}
		// The socket is another one. Whether the program is, its agent knows.
		asked := make(chan answer, 1)
		go func() {
			now, err := instanceOf(pid, nil)
			asked <- answer{fi, now, err}
		}()
		p.asked = asked
		if !debugged(pid) {
			wait = instanceTimeout // it takes far less
		}
	}
	select {
	case a := <-p.asked:
		p.asked = nil
		if a.err != nil {
			return false // it may not listen yet: look again
		}
		p.socket = a.socket
		return a.instance != p.instance
	case <-time.After(wait):
		return false
	}
}

var instanceTimeout = 2 * time.Second

// instanceOf asks the agent of process pid for its proto.Response.Instance.
// held is as in ask.
func instanceOf(pid int, held func()) (string, error) {
	resp, err := ask(pid, proto.Request{}, instanceTimeout, nil, held)
	if err != nil {
		return "", err
	}
	return resp.Instance, nil
}
