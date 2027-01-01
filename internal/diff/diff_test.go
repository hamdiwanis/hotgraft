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
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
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

// TestNested changes a string inside literals nested deeper and deeper: in a
// function, and in a package-level variable.
func TestNested(t *testing.T) {
	nested := func(depth int, leaf string) string {
		lit := `&n{s: "` + leaf + `"}`
		for range depth {
			lit = "&n{in: []*n{nil, " + lit + "}}"
		}
		return lit
	}
	src := func(in, global string) string {
		return "package main\n\ntype n struct {\n\ts  string\n\tin []*n\n}\n\nfunc show() *n { return " + in + " }\n\nvar tree = " + global +
			"\n\nfunc main() { println(show(), tree) }\n"
	}
	dir := t.TempDir()
	for _, depth := range []int{1, 4, 9, 40} {
		was := compile(t, dir, "a", src(nested(depth, "app v1"), nested(depth, "app v1")))
		for _, tc := range []struct {
			name, src       string
			changed, values []string
		}{
			{"nothing", src(nested(depth, "app v1"), nested(depth, "app v1")), nil, nil},
			{"function", src(nested(depth, "app v2"), nested(depth, "app v1")), []string{"main.show"}, nil},
			{"variable", src(nested(depth, "app v1"), nested(depth, "app v2")), nil, []string{"main.tree"}},
		} {
			res, err := Objects(was, compile(t, dir, "b", tc.src), "main")
			if err != nil {
				t.Fatal(err)
			}
			var values []string
			for _, v := range res.Values {
				values = append(values, v.Name)
			}
			if !slices.Equal(res.Changed, tc.changed) || !slices.Equal(values, tc.values) || len(res.Warnings) > 0 {
				t.Errorf("%d deep, %s: changed %v, values %v, warnings %q", depth, tc.name, res.Changed, values, res.Warnings)
			}
		}
	}
}

// TestHasherLoops hashes data that refers to itself. The numbers in the names
// and where the hasher comes from must not matter; every byte must.
func TestHasherLoops(t *testing.T) {
	object := func(offset int, leaf string) *hasher {
		name := func(i int) string { return fmt.Sprint("main..stmp_", i+offset) }
		syms := map[string]*obj.ObjSymbol{}
		add := func(i int, data string, refs ...int) {
			s := &obj.ObjSymbol{Name: name(i), Kind: symkind.SDATA, Data: []byte(data)}
			for _, r := range refs {
				s.Reloc = append(s.Reloc, obj.Reloc{Offset: 8 * len(s.Reloc), SymName: name(r)})
			}
			syms[s.Name] = s
		}
		add(0, "a", 1, 2)
		add(1, "b", 0, 3) // 0 and 1 refer to each other
		add(2, "c", 2, 3) // and 2 to itself
		add(3, leaf)
		add(4, "d", 1)
		return newHasher(syms, "main")
	}
	sums := func(x *hasher, offset int, order ...int) (out [5][32]byte) {
		for _, i := range order {
			out[i] = x.of(fmt.Sprint("main..stmp_", i+offset)).sum
		}
		return out
	}
	want := sums(object(0, "leaf"), 0, 0, 1, 2, 3, 4)
	for _, order := range [][]int{{4, 3, 2, 1, 0}, {2, 0, 4, 1, 3}, {1, 0, 3, 4, 2}} {
		if got := sums(object(7, "leaf"), 7, order...); got != want {
			t.Errorf("hashed in the order %v: other sums than in the order 0 to 4", order)
		}
	}
	for i, sum := range sums(object(0, "Leaf"), 0, 0, 1, 2, 3, 4) {
		if sum == want[i] || want[i] == [32]byte{} {
			t.Errorf("symbol %d: the same sum %x with another leaf", i, sum)
		}
	}
}

// TestLinkname changes a function that go:linkname puts into another package.
func TestLinkname(t *testing.T) {
	const src = "package main\n\nimport _ \"unsafe\"\n\n//go:linkname hidden example.com/app/lib.hidden\nfunc hidden() string { return %q }\n\nfunc main() {}\n"
	if got := changed(t, sprintf(src, "app v1"), sprintf(src, "app v2")); !slices.Equal(got, []string{"example.com/app/lib.hidden"}) {
		t.Errorf("changed = %v, want [example.com/app/lib.hidden]", got)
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
	files, err := archives.Go{Cmd: filepath.Join(runtime.GOROOT(), "bin", "go"), Env: []string{"GOTOOLCHAIN=local"}}.Linked(dir, []string{"embed", "fmt", "testing"})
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
	return compileWith(t, dir, name, pkgPath, src, importcfg(t))
}

func compileWith(t *testing.T, dir, name, pkgPath, src, importcfg string) Object {
	t.Helper()
	f := filepath.Join(dir, name+".go")
	if err := os.WriteFile(f, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, name+".o")
	gobin := filepath.Join(runtime.GOROOT(), "bin", "go")
	c := exec.Command(gobin, append([]string{"tool", "compile", "-p", pkgPath, "-l", "-importcfg", importcfg, "-o", out}, append(ReportFlags, f)...)...)
	c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	b, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("compile: %v\n%s", err, b)
	}
	var r Report
	for part := range slices.Chunk(b, 1000) { // as from a pipe, at no line's end
		if n, err := r.Write(part); n != len(part) || err != nil {
			t.Fatal(n, err)
		}
	}
	caps, leaks := r.Parse(map[string][]byte{f: []byte(src)})
	return Object{File: out, Captures: func() Captures { return caps }, Leaks: func() Leaks { return leaks }, Export: func(pkgPath string) ([]byte, error) {
		cfg, err := os.ReadFile(importcfg)
		if err != nil {
			return nil, err
		}
		_, file, _ := strings.Cut(string(cfg), "packagefile "+pkgPath+"=")
		file, _, _ = strings.Cut(file, "\n")
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		// It is the first member, as in build.ExportData.
		var size int
		if _, err := fmt.Sscan(string(data[56:66]), &size); err != nil {
			return nil, err
		}
		return data[68:][:size], nil
	}}
}

// importcfgWith adds a package to a copy of an importcfg.
func importcfgWith(t *testing.T, importcfg, pkgPath, file string) string {
	t.Helper()
	cfg, err := os.ReadFile(importcfg)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(t.TempDir(), "importcfg")
	if err := os.WriteFile(f, fmt.Appendf(cfg, "packagefile %s=%s\n", pkgPath, file), 0o644); err != nil {
		t.Fatal(err)
	}
	return f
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
		{"array size in a signature",
			"package main\n\nconst n = 4\n\nfunc sum(a [n]int) int { return a[0] + a[n-1] }\n\nfunc main() { println(sum([n]int{1})) }\n",
			"package main\n\nconst n = 40\n\nfunc sum(a [n]int) int { return a[0] + a[n-1] }\n\nfunc main() { println(sum([n]int{1})) }\n",
			"signature changed (a type or constant in it did): main.sum"},
		{"alias in a signature",
			"package main\n\ntype id = int\n\nfunc show(x id) { println(x) }\n\nfunc main() { show(id(65)) }\n",
			"package main\n\ntype id = string\n\nfunc show(x id) { println(x) }\n\nfunc main() { show(id(rune(65))) }\n",
			"signature changed (a type or constant in it did): main.show"},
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
		{"global's initial value, now computed",
			"package main\n\nvar greeting = \"hi\"\n\nfunc hello() string { return \"hello\" }\n\nfunc main() { println(greeting, hello()) }\n",
			"package main\n\nvar greeting = hello()\n\nfunc hello() string { return \"hello\" }\n\nfunc main() { println(greeting, hello()) }\n",
			"initialization changed (it only runs at startup): main.init"},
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
		{"type parameter renamed", "func F[S []E, E any](s S, e E) {}", "func F[L []T, T any](s L, e T) {}", false},
		{"receiver's type parameter renamed", "type T[P, Q any] struct{}\nfunc (*T[P, Q]) M(Q) {}", "type T[P, Q any] struct{}\nfunc (*T[_, P]) M(P) {}", false},
		{"alias's type parameter renamed", "type A[P any] = []P", "type A[Q any] = []Q", false},
		{"type parameters swapped", "func F[S, T any](s S, t T) {}", "func F[T, S any](s S, t T) {}", true},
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

// The object does not always say what type of another package a variable has.
func TestVariableOfOtherPackage(t *testing.T) {
	prog := func(typ, use string) string {
		return "package main\n\nimport (\n\t\"fmt\"\n\t\"reflect\"\n)\n\nvar v " + typ + "\n\nfunc main() { fmt.Println(" + use + ") }\n"
	}
	const text = "v != nil, reflect.Int"
	for _, tc := range []struct {
		name, old, new, use string
		changed             bool
	}{
		{"same", "*reflect.StructField", "*reflect.StructField", text, false},
		{"its type gets used", "*reflect.StructField", "*reflect.StructField", "v, reflect.Int", false},
		{"another type", "*reflect.StructField", "*reflect.SliceHeader", text, true},
		{"another type, used", "*reflect.StructField", "*fmt.State", "v, reflect.Int", true},
	} {
		if got := hasWarning(objects(t, "main", prog(tc.old, text), prog(tc.new, tc.use)), "main.v"); got != tc.changed {
			t.Errorf("%s: reported %v, want %v", tc.name, got, tc.changed)
		}
	}
}

// The objects compared last are kept, but not more than fit: a large program
// has packages that take a hundred MB each.
func TestSymCache(t *testing.T) {
	saved := symCache.objs
	size := symCache.size
	defer func() { symCache.objs, symCache.size = saved, size }()
	symCache.objs, symCache.size = nil, 0
	add := func(key string, size int64) {
		t.Helper()
		syms := map[string]*obj.ObjSymbol{key: nil}
		if got := cached(key, &parsed{key, size, syms}); got == nil || len(got) != 1 {
			t.Fatalf("%s: got %v", key, got)
		}
	}
	keys := func() (s string) {
		var sum int64
		for _, p := range symCache.objs {
			s += p.key
			sum += p.size
		}
		if sum != symCache.size {
			t.Errorf("%s: %d bytes, counted %d", s, sum, symCache.size)
		}
		return s
	}
	const quarter = cacheSize / 4
	for _, k := range []string{"a", "b", "c", "d"} {
		add(k, quarter)
	}
	if got := keys(); got != "abcd" {
		t.Errorf("kept %q, want all of abcd", got)
	}
	if cached("a", nil) == nil || cached("x", nil) != nil {
		t.Error("a is missing, or x is there")
	}
	add("a", quarter) // there already
	add("e", quarter)
	if got := keys(); got != "cdae" {
		t.Errorf("kept %q, want what was used last: cdae", got)
	}
	add("large", 10*cacheSize)
	if got := keys(); got != "large" {
		t.Errorf("kept %q, want the last one, however large", got)
	}
	add("f", 1)
	if got := keys(); got != "f" {
		t.Errorf("kept %q, want f", got)
	}
}

// What is kept of an object has no debug information and no part of the file.
func TestCompactSymbols(t *testing.T) {
	o := compile(t, t.TempDir(), "a", "package main\n\ntype T struct{ A, B int }\n\nvar big [1 << 20]byte\n\nvar p = &T{1, 2}\n\nfunc f(t *T) int { return t.A + int(big[t.B]) }\n\nfunc main() { println(f(p)) }\n")
	syms, err := readSymbols(o.File, "main")
	if err != nil {
		t.Fatal(err)
	}
	for name, s := range syms {
		if strings.HasPrefix(name, "go:info.") {
			t.Errorf("debug information: %s", name)
		}
		if f := s.Func; f != nil && (len(f.PCLine) > 32 || len(f.PCSP)+len(f.InlTree) > 0 || len(f.File) != 1 && name == "main.f") {
			t.Errorf("%s: %+v", name, f)
		}
		if cap(s.Data) != len(s.Data) {
			t.Errorf("%s: %d bytes with room for %d", name, len(s.Data), cap(s.Data))
		}
	}
	if s := syms["main.big"]; s == nil || s.Size != 1<<20 || len(s.Data) != 1<<20 {
		t.Errorf("main.big: %v", s)
	}
}
