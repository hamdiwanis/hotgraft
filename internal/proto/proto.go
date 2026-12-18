// Package proto is the wire format between the hotgraft command and the agent
// running inside the target process: one JSON request and one JSON response
// per connection on a Unix socket.
package proto

import (
	"fmt"
	"os"
	"path/filepath"
)

// Request asks the agent to load Funcs from the object file Object, compiled
// for package PkgPath ("main" for a main package), and redirect the host's
// functions of the same names to them.
type Request struct {
	Object  string   `json:"object"`
	PkgPath string   `json:"pkg_path"`
	Funcs   []string `json:"funcs"`
}

// Response reports the result. Steps holds per-function details and timings.
type Response struct {
	OK     bool     `json:"ok"`
	Error  string   `json:"error,omitempty"`
	Steps  []string `json:"steps,omitempty"`
	Micros int64    `json:"micros"`
}

// SocketPath is where the agent of process pid listens.
func SocketPath(pid int) string {
	return filepath.Join(os.TempDir(), fmt.Sprintf("hotgraft-%d.sock", pid))
}
