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
	// Archives are compiled packages to take code from when the patch uses
	// something the running program never linked (a std function it never
	// called, a package it never imported).
	Archives []Archive `json:"archives,omitempty"`
}

// Archive is a compiled package archive (a build-cache .a file).
type Archive struct {
	Path    string `json:"path"`
	PkgPath string `json:"pkg_path"`
}

// Response reports the result. Steps holds per-function details and timings.
type Response struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// Unresolved lists symbols neither the program nor the request provides;
	// the caller can retry with the archives of their packages.
	Unresolved []string `json:"unresolved,omitempty"`
	// NeedsRestart means the patch can never be applied to this process, for
	// example because it needs a package whose initialization never ran.
	NeedsRestart bool     `json:"needs_restart,omitempty"`
	Steps        []string `json:"steps,omitempty"`
	Micros       int64    `json:"micros"`
	PoolUsed     int64    `json:"pool_used,omitempty"` // bytes of the code pool in use after this patch
	PoolSize     int64    `json:"pool_size,omitempty"`
}

// SocketPath is where the agent of process pid listens: a folder only the
// user can open (see SocketDir).
func SocketPath(pid int) string {
	return filepath.Join(socketDir(), fmt.Sprintf("%d.sock", pid))
}

// socketDir is $XDG_RUNTIME_DIR/hotgraft when that is set (Linux sessions
// have one, private to the user), otherwise hotgraft-<uid> in the temp
// directory.
func socketDir() string {
	if d := os.Getenv("XDG_RUNTIME_DIR"); filepath.IsAbs(d) {
		return filepath.Join(d, "hotgraft")
	}
	if uid := os.Getuid(); uid >= 0 {
		return filepath.Join(os.TempDir(), fmt.Sprintf("hotgraft-%d", uid))
	}
	// Windows has no uid; its temp directory is already per-user
	// (%LOCALAPPDATA%\Temp, readable only by the user).
	return filepath.Join(os.TempDir(), "hotgraft")
}

// SocketDir creates the socket folder if needed and checks that only the
// current user can reach it. Anyone who can connect to an agent can load code
// into its process, and on Linux the temp directory is shared, so a folder
// that is a symlink, belongs to someone else or is open to others is refused.
func SocketDir() (string, error) {
	dir := socketDir()
	if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
		return "", err
	}
	if err := checkPrivate(dir); err != nil {
		return "", fmt.Errorf("socket folder %s: %w", dir, err)
	}
	return dir, nil
}
