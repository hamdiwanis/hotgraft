//go:build unix

package proto

import (
	"os"
	"path/filepath"
	"reflect"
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

// XDG_RUNTIME_DIR can name a folder that is gone (the session ended) or is
// someone else's (after su): the temp directory has to do then.
func TestSocketDirFallback(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	file := filepath.Join(tmp, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, xdg := range []string{"", "relative", filepath.Join(tmp, "gone"), file, "/"} {
		if xdg == "/" && os.Getuid() == 0 {
			continue // root's own
		}
		t.Setenv("XDG_RUNTIME_DIR", xdg)
		dir, err := SocketDir()
		if err != nil || filepath.Dir(dir) != tmp {
			t.Errorf("XDG_RUNTIME_DIR=%q: %s, %v, want a folder in %s", xdg, dir, err, tmp)
		}
	}
}

func TestPrivateDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	for range 2 {
		if err := PrivateDir(dir); err != nil {
			t.Fatal(err)
		}
	}
	os.Chmod(dir, 0o750)
	if err := PrivateDir(dir); err == nil {
		t.Error("a folder the group can read was accepted")
	}
	if err := PrivateDir(filepath.Join(dir, "no", "parent")); err == nil {
		t.Error("a folder in a missing one was created")
	}
}

// A request for one package has it in the fields that older agents know.
func TestRequestAll(t *testing.T) {
	a, b := Package{Object: "a.o", PkgPath: "a", Funcs: []string{"a.F"}, Closures: map[string]string{"a.F.func1": "a.F.func2"}, Init: []string{"x"}}, Package{Object: "b.o", PkgPath: "b"}
	flat := Request{Object: a.Object, PkgPath: a.PkgPath, Funcs: a.Funcs, Closures: a.Closures, Init: a.Init}
	both := flat
	both.Packages = []Package{b}
	for _, tc := range []struct {
		req  Request
		want []Package
	}{{Request{}, nil}, {flat, []Package{a}}, {Request{Packages: []Package{a, b}}, []Package{a, b}}, {both, []Package{a, b}}} {
		if got := tc.req.All(); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("got %+v, want %+v", got, tc.want)
		}
	}
}
