package diff

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/archives"
)

// compile compiles one file of package main and returns the object.
func compile(t *testing.T, dir, name, src string) Object {
	t.Helper()
	return compilePkg(t, dir, name, "main", src)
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

// importcfg returns the file that tells the compiler where fmt and what it
// imports are.
func importcfg(t *testing.T) string {
	t.Helper()
	data, err := fmtArchives()
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "importcfg")
	if err := os.WriteFile(f, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

var fmtArchives = sync.OnceValues(func() ([]byte, error) {
	dir, err := filepath.Abs(".")
	if err != nil {
		return nil, err
	}
	files, err := archives.Go{Cmd: filepath.Join(runtime.GOROOT(), "bin", "go"), Env: []string{"GOTOOLCHAIN=local"}}.Linked(dir, []string{"fmt"})
	if err != nil {
		return nil, err
	}
	var cfg strings.Builder
	for pkg, file := range files {
		fmt.Fprintf(&cfg, "packagefile %s=%s\n", pkg, file)
	}
	return []byte(cfg.String()), nil
})

// compilePkg compiles one file as package pkgPath and returns the object.
func compilePkg(t *testing.T, dir, name, pkgPath, src string) Object {
	t.Helper()
	f := filepath.Join(dir, name+".go")
	if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, name+".o")
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	c := exec.Command(gobin, "tool", "compile", "-p", pkgPath, "-l", ClosureFlag, "-importcfg", importcfg(t), "-o", out, f)
	c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	b, err := c.CombinedOutput()
	caps, msg := ParseCaptures(string(b), map[string][]byte{f: []byte(src)})
	if err != nil {
		t.Fatalf("compile: %v\n%s", err, msg)
	}
	if msg = strings.TrimSpace(msg); msg != "" {
		t.Fatalf("unexpected compiler output: %s", msg)
	}
	return Object{File: out, Captures: func() Captures { return caps }}
}

func objects(t *testing.T, pkgPath, before, after string) *Result {
	t.Helper()
	dir := t.TempDir()
	res, err := Objects(compilePkg(t, dir, "a", pkgPath, before), compilePkg(t, dir, "b", pkgPath, after), pkgPath)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func hasWarning(r *Result, part string) bool {
	return slices.ContainsFunc(r.Warnings, func(w string) bool { return strings.Contains(w, part) })
}

func TestWarnings(t *testing.T) {
	for _, tc := range []struct {
		name, before, after, want string
	}{
		{"field types swapped (same layout)",
			"package main\n\ntype Pair struct{ A *int; B *string }\n\nvar P Pair\n\nfunc main() { println(P.A, P.B) }\n",
			"package main\n\ntype Pair struct{ A *string; B *int }\n\nvar P Pair\n\nfunc main() { println(P.A, P.B) }\n",
			"type changed"},
		{"fields swapped",
			"package main\n\ntype Pair struct{ A, B int }\n\nvar P Pair\n\nfunc main() { println(P.A, P.B) }\n",
			"package main\n\ntype Pair struct{ B, A int }\n\nvar P Pair\n\nfunc main() { println(P.A, P.B) }\n",
			"type changed"},
		{"global of another type, same size",
			"package main\n\nvar x int64\n\nfunc main() { println(x) }\n",
			"package main\n\nvar x float64\n\nfunc main() { println(x) }\n",
			"global changed type"},
		{"global's initial value",
			"package main\n\nvar greeting = \"hi\"\n\nfunc main() { println(greeting) }\n",
			"package main\n\nvar greeting = \"hello\"\n\nfunc main() { println(greeting) }\n",
			"initial value changed"},
		{"init body",
			"package main\n\nvar n int\n\nfunc init() { n = 1 }\n\nfunc main() { println(n) }\n",
			"package main\n\nvar n int\n\nfunc init() { n = 2 }\n\nfunc main() { println(n) }\n",
			"initialization changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r := objects(t, "main", tc.before, tc.after); !hasWarning(r, tc.want) {
				t.Errorf("warnings = %q, want one containing %q", r.Warnings, tc.want)
			}
		})
	}
}

// A closure created in init (a handler it registers) is patched like any
// other, with its parent: the warning is only for init's own code.
func TestInitClosure(t *testing.T) {
	src := "package main\n\nvar h func() string\n\nfunc init() { h = func() string { return %q } }\n\nfunc main() { println(h()) }\n"
	r := objects(t, "main", fmt.Sprintf(src, "a"), fmt.Sprintf(src, "b"))
	if want := []string{"main.init.0", "main.init.0.func1"}; len(r.Warnings) > 0 || !slices.Equal(r.Changed, want) {
		t.Errorf("changed = %v, warnings = %q; want %v and none", r.Changed, r.Warnings, want)
	}
}

// Symbol names spell a dot in the last element of a package path as %2e.
func TestDottedPackagePath(t *testing.T) {
	src := "package lib\n\nfunc Hello() string { return %q }\n"
	r := objects(t, "example.com/lib.v1", fmt.Sprintf(src, "v1"), fmt.Sprintf(src, "v2"))
	if !slices.Equal(r.Changed, []string{"example.com/lib%2ev1.Hello"}) {
		t.Errorf("changed = %v, want [example.com/lib%%2ev1.Hello]", r.Changed)
	}
}

// The body of a range-over-func loop is its own function, F-range1: it
// belongs to F, not a new function.
func TestRangeFuncBody(t *testing.T) {
	src := `package main

func seq(yield func(int) bool) { yield(1) }

func F() (n int) {
	for v := range seq {
		n += v * %d
	}
	return n
}

func main() { println(F()) }
`
	r := objects(t, "main", fmt.Sprintf(src, 1), fmt.Sprintf(src, 2))
	if want := []string{"main.F", "main.F-range1"}; !slices.Equal(r.Changed, want) || len(r.Added) > 0 {
		t.Errorf("changed = %v, added = %v; want %v and none", r.Changed, r.Added, want)
	}
}

func writeFile(t *testing.T, dir, src string) []string {
	t.Helper()
	f := filepath.Join(dir, "x.go")
	if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return []string{f}
}

func TestSignatureChanges(t *testing.T) {
	before := `package p

type T[E any] struct{}

func F(a, b int) string        { return "" }
func G(x int) (int, error)     { return 0, nil }
func (t *T[E]) M(e E) bool     { return true }
func (T[E]) N()                {}
func H(s string)               {}
func init()                    {}
`
	after := `package p

type T[E any] struct{}

// Renamed parameters and grouping do not change a signature.
func F(x int, y int) string    { return "x" }
func G(x int) (int, bool)      { return 0, false }
func (t T[E]) M(e E) bool      { return true }
func (T[E]) N()                {}
func H(s string, more ...int)  {}
func init()                    {}
func New()                     {}
`
	old, err := Signatures(writeFile(t, t.TempDir(), before))
	if err != nil {
		t.Fatal(err)
	}
	cur, err := Signatures(writeFile(t, t.TempDir(), after))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := SignatureChanges(old, cur), []string{"G", "H", "T.M"}; !slices.Equal(got, want) {
		t.Errorf("SignatureChanges = %v, want %v", got, want)
	}
}

// Two names of one type are the same signature, unless the package or the
// function gives one of them another meaning.
func TestSignatureAliases(t *testing.T) {
	for _, tc := range []struct {
		name, before, after string
		changed             bool
	}{
		{"any", "func F(x interface{}, m map[string]interface{}) {}", "func F(x any, m map[string]any) {}", false},
		{"nested", "func F(f func(...interface{}) []byte) {}", "func F(f func(...any) []uint8) {}", false},
		{"rune", "func F() (rune, int32) { return 0, 0 }", "func F() (int32, rune) { return 0, 0 }", false},
		{"receiver", "type T struct{}\nfunc (T) M(x interface{}) {}", "type T struct{}\nfunc (T) M(x any) {}", false},
		{"other type", "func F(x any) {}", "func F(x interface{ M() }) {}", true},
		{"size", "func F(x byte) {}", "func F(x int8) {}", true},
		{"own any", "func F(x interface{}) {}", "type any int\nfunc F(x any) {}", true},
		{"own any, same name", "func F(x any) {}", "type any int\nfunc F(x any) {}", true},
		{"own uint8", "func F(x byte) {}", "type uint8 string\nfunc F(x uint8) {}", true},
		{"type parameter", "func F[T int](x interface{}) {}", "func F[any int](x any) {}", true},
		{"receiver's type parameter", "type T[P int] struct{}\nfunc (T[P]) M(x interface{}) {}", "type T[P int] struct{}\nfunc (T[any]) M(x any) {}", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old, err := Signatures(writeFile(t, t.TempDir(), "package p\n"+tc.before))
			if err != nil {
				t.Fatal(err)
			}
			cur, err := Signatures(writeFile(t, t.TempDir(), "package p\n"+tc.after))
			if err != nil {
				t.Fatal(err)
			}
			if got := SignatureChanges(old, cur); (len(got) > 0) != tc.changed {
				t.Errorf("SignatureChanges = %v, want a change: %v\n%v\n%v", got, tc.changed, old, cur)
			}
		})
	}
}

func TestAPI(t *testing.T) {
	base := `package p

const Limit = 10

var Names = []string{"a"}

func F() int { return 1 }

func Map[T any](s []T, f func(T) T) []T { for i := range s { s[i] = f(s[i]) }; return s }
`
	api := func(src string) string {
		h, err := API(writeFile(t, t.TempDir(), src))
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	want := api(base)
	for _, tc := range []struct {
		name, src string
		same      bool
	}{
		{"function body", strings.Replace(base, "return 1", "return 2", 1), true},
		{"comment and blank lines", "// Package p.\n\n\n" + strings.Replace(base, "func F", "// F is F.\nfunc F", 1), true},
		{"variable's value", strings.Replace(base, `{"a"}`, `{"b"}`, 1), true},
		{"constant", strings.Replace(base, "Limit = 10", "Limit = 20", 1), false},
		{"generic body", strings.Replace(base, "s[i] = f(s[i])", "s[i] = f(f(s[i]))", 1), false},
		{"signature", strings.Replace(base, "func F() int", "func F() int64", 1), false},
	} {
		if got := api(tc.src) == want; got != tc.same {
			t.Errorf("%s: same API = %v, want %v", tc.name, got, tc.same)
		}
	}
}
