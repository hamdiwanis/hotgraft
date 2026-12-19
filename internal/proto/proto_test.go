//go:build unix

package proto

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSocketDir(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", base)
	dir, err := SocketDir()
	if err != nil {
		t.Fatal(err)
	}
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Fatalf("mode %v, want 0700", fi.Mode().Perm())
	}
	if p := SocketPath(42); filepath.Dir(p) != dir {
		t.Fatalf("SocketPath %s is not in %s", p, dir)
	}

	// Open to other users: refused.
	os.Chmod(dir, 0o777)
	if _, err := SocketDir(); err == nil {
		t.Fatal("a folder with mode 0777 was accepted")
	}

	// A symlink in its place (someone pointing it elsewhere): refused.
	os.Remove(dir)
	target := t.TempDir()
	os.Chmod(target, 0o700)
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := SocketDir(); err == nil {
		t.Fatal("a symlink was accepted")
	}
}
