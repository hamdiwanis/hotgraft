package main

import (
	"encoding/json"
	"net"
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

// replaced reports whether the program replaced itself and lost patches. One
// that has none yet can do so: it runs the same code again.
func (p *process) replaced() bool {
	if p.instance == "" {
		return false
	}
	pid := p.cmd.Process.Pid
	fi, err := os.Lstat(proto.SocketPath(pid))
	if err != nil || p.socket != nil && os.SameFile(fi, p.socket) && fi.ModTime().Equal(p.socket.ModTime()) {
		return false
	}
	// The socket is another one. Whether the program is, its agent knows.
	now, err := instanceOf(pid)
	if err != nil {
		return false // it may not listen yet: look again
	}
	p.socket = fi
	return now != p.instance
}

// instanceOf asks the agent of process pid for its proto.Response.Instance.
func instanceOf(pid int) (string, error) {
	if _, err := proto.SocketDir(); err != nil {
		return "", err
	}
	c, err := net.DialTimeout("unix", proto.SocketPath(pid), 2*time.Second)
	if err != nil {
		return "", err
	}
	defer c.Close()
	_ = c.SetDeadline(time.Now().Add(2 * time.Second))
	if err := json.NewEncoder(c).Encode(proto.Request{}); err != nil {
		return "", err
	}
	var resp proto.Response
	err = json.NewDecoder(c).Decode(&resp)
	return resp.Instance, err
}
