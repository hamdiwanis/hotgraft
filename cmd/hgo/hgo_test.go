package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/diff"
)

func TestVersionLess(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"1.21", "1.25", true},
		{"1.25", "1.25", false},
		{"1.25.3", "1.25", false},
		{"1.25", "1.25.1", true},
		{"1.9", "1.25", true},
		{"1.26", "1.25", false},
	} {
		if got := versionLess(tc.a, tc.b); got != tc.want {
			t.Errorf("versionLess(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestOrder(t *testing.T) {
	r := &runner{dirs: []string{"/app", "/app/api", "/app/store", "/app/util"}, sessions: map[string]*session{
		"/app":       {importPath: "example.com/app", imports: []string{"example.com/app/api", "fmt"}},
		"/app/api":   {importPath: "example.com/app/api", imports: []string{"example.com/app/store", "example.com/app/util"}},
		"/app/store": {importPath: "example.com/app/store", imports: []string{"example.com/app/util"}},
		"/app/util":  {importPath: "example.com/app/util"},
	}}
	order := r.order()
	pos := func(d string) int { return slices.Index(order, d) }
	for d, s := range r.sessions {
		for _, imp := range s.imports {
			for dd, ss := range r.sessions {
				if ss.importPath == imp && pos(dd) > pos(d) {
					t.Errorf("order %v: %s before its import %s", order, d, dd)
				}
			}
		}
	}
	got := r.importers("example.com/app/util")
	slices.Sort(got)
	if want := []string{"/app/api", "/app/store"}; !slices.Equal(got, want) {
		t.Errorf("importers(util) = %v, want %v", got, want)
	}
}

func TestPackageDirRejectsFiles(t *testing.T) {
	_, err := packageDir("go", "main.go", nil)
	if err == nil || !strings.Contains(err.Error(), "not files") {
		t.Errorf("packageDir(main.go) = %v, want an error about files", err)
	}
}

// A pattern is not a folder, although Windows says that ./... is one.
func TestPackageDirPattern(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "a.go": "package app\n", "b/b.go": "package b\n"} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700), os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	if got, err := packageDir("go", "./...", nil); err == nil || !strings.Contains(err.Error(), "more than one package") {
		t.Errorf("packageDir(./...) = %q, %v, want an error about several packages", got, err)
	}
	if got, err := packageDir("go", "./b/...", nil); err != nil || filepath.Base(got) != "b" {
		t.Errorf("packageDir(./b/...) = %q, %v, want the folder b", got, err)
	}
}

func TestExitError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	p, err := startProcess("sh", []string{"-c", "exit 3"}, false)
	if err != nil {
		t.Fatal(err)
	}
	<-p.done
	var code exitCode
	if err := p.exitError(); !errors.As(err, &code) || code != 3 {
		t.Errorf("exitError = %v, want exit code 3", err)
	}
	p, err = startProcess("sh", []string{"-c", "kill -INT $$"}, false)
	if err != nil {
		t.Fatal(err)
	}
	<-p.done
	if err := p.exitError(); !errors.As(err, &code) || code != 130 {
		t.Errorf("exitError after SIGINT = %v, want exit code 130", err)
	}
	if _, err := exec.LookPath("true"); err == nil {
		p, _ = startProcess("true", nil, false)
		<-p.done
		if err := p.exitError(); err != nil {
			t.Errorf("exitError of a clean exit = %v, want nil", err)
		}
	}
}

func TestMessages(t *testing.T) {
	for in, want := range map[string]string{
		"example.com/app/store.(*DB).Get": "store.(*DB).Get",
		"example.com/lib%2ev1.Hello":      "lib.v1.Hello",
		"main.main.func1":                 "main.main.func1",
		"slices.Sort[go.shape.int]":       "slices.Sort[go.shape.int]",
	} {
		if got := shortName(in); got != want {
			t.Errorf("shortName(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"type changed (not supported): example.com/app/store.Pair":            "type changed: store.Pair",
		"initialization changed (it only runs at startup): main.init.0":       "initialization changed: main.init.0",
		"load: code pool full (3 KiB of patches loaded); a restart starts...": "load: code pool full (3 KiB of patches loaded); a restart starts...",
	} {
		if got := reason(in); got != want {
			t.Errorf("reason(%q) = %q, want %q", in, got, want)
		}
	}
	if got := names([]string{"a.A", "a.B", "a.C", "a.D", "a.E", "a.F"}); got != "a.A, a.B, a.C, a.D, +2 more" {
		t.Errorf("names = %q", got)
	}
	wrappers := &diff.Result{Wrappers: []string{"go:struct { main.S }.F", "main.(*S).F"}}
	if got := new(compiled).names(wrappers); !slices.Equal(got, []string{"main.(*S).F"}) {
		t.Errorf("names of a patch of wrappers = %q", got)
	}
}

func short(t *testing.T, d *time.Duration, to time.Duration) {
	old := *d
	*d = to
	t.Cleanup(func() { *d = old })
}

// stderr returns what f prints there.
func stderr(t *testing.T, f func()) string {
	t.Helper()
	file, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	old := os.Stderr
	os.Stderr = file
	defer func() { os.Stderr = old }()
	f()
	out, err := os.ReadFile(file.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}
