package proto

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"time"
)

// Listen listens at path, which is in the socket folder, for the current user
// alone.
func Listen(path string) (net.Listener, error) {
	// Left by a killed process that had the same id.
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, err
	}
	return ln, nil
}

// Serve answers requests, one for each connection, until ln is closed.
func Serve[Req, Resp any](ln net.Listener, answer func(Req) Resp) {
	Accept(ln, func(c net.Conn) { go Answer(c, answer) })
}

// Accept calls serve for each connection, until ln is closed.
func Accept(ln net.Listener, serve func(net.Conn)) {
	var wait time.Duration
	for {
		c, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			// The program may be out of file descriptors for now. hgo is in
			// the queue and can wait for one, or asks again if the system
			// dropped it (macOS).
			wait = min(max(2*wait, 5*time.Millisecond), 250*time.Millisecond)
			time.Sleep(wait)
			continue
		}
		wait = 0
		serve(c)
	}
}

// Answer answers the request that comes over c, and closes it.
func Answer[Req, Resp any](c net.Conn, answer func(Req) Resp) {
	defer c.Close()
	var req Req
	if err := json.NewDecoder(c).Decode(&req); err != nil {
		return
	}
	_ = json.NewEncoder(c).Encode(answer(req))
	// Close only once hgo has read the response and hung up. The
	// decoder can leave bytes unread (the newline after the
	// request), and on Windows closing a socket with unread data
	// resets the connection, which can discard the response
	// before hgo reads it.
	if uc, ok := c.(*net.UnixConn); ok {
		_ = uc.CloseWrite()
	}
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, _ = io.Copy(io.Discard, c)
}
