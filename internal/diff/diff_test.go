package diff

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// compile compiles one file of package main and returns the object.
func compile(t *testing.T, dir, name, src string) string {
	t.Helper()
	f := filepath.Join(dir, name+".go")
	if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, name+".o")
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	c := exec.Command(gobin, "tool", "compile", "-p", "main", "-l", "-o", out, f)
	c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v\n%s", err, b)
	}
	return out
}

func changed(t *testing.T, before, after string) []string {
	t.Helper()
	dir := t.TempDir()
	res, err := Objects(compile(t, dir, "a", before), compile(t, dir, "b", after), "main")
	if err != nil {
		t.Fatal(err)
	}
	return res.Changed
}

const prog = `package main

func msg() string { return %q }

func other() string { return "same" }

func main() { println(msg(), other()) }
`

func TestStringSameLength(t *testing.T) {
	got := changed(t, sprintf(prog, "app v1"), sprintf(prog, "app v2"))
	if !slices.Equal(got, []string{"main.msg"}) {
		t.Errorf("changed = %v, want [main.msg]", got)
	}
}

func TestNoChange(t *testing.T) {
	if got := changed(t, sprintf(prog, "x"), sprintf(prog, "x")+"\n// comment\n"); len(got) != 0 {
		t.Errorf("changed = %v, want none", got)
	}
}

func sprintf(format, s string) string {
	return fmt.Sprintf(format, s)
}
