package diff

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const structsHead = `package main

import "fmt"

var sink any
var list []user

func main() { fmt.Println(show(&user{Name: "a"}), sink, list) }

`

// comparedStructs compares two versions of a program, as hgo does with
// -struct-fields.
func comparedStructs(t *testing.T, before, after string) *Result {
	t.Helper()
	dir := t.TempDir()
	cfg := importcfg(t)
	a := compileWith(t, dir, "a", "main", structsHead+before, cfg)
	b := compileWith(t, dir, "b", "main", structsHead+after, cfg)
	var err error
	if b.Structs, err = Relayouts([]Compared{{a.File, b.File, "main"}}, nil); err != nil {
		t.Fatal(err)
	}
	res, err := Objects(a, b, "main")
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func TestLayouts(t *testing.T) {
	const show = "func show(u *user) string { sink = *u; return u.Name }\n"
	for _, tc := range []struct{ name, before, after, layouts, changed, outdated, resized, warnings string }{
		{"new field",
			"type user struct {\n\tName string\n\tAge  int\n}\n" + show,
			"type user struct {\n\tName string\n\tAge  int\n\tMail string\n}\n" + show,
			"*type:main.user", "main.main main.show", "main.main main.show", "", ""},
		{"new field at the front, and code that is the same",
			"type user struct {\n\tName string\n\tA    int32\n}\n" + show + "func get(u *user) *user { return u }\n",
			"type user struct {\n\tName string\n\tA, B int32\n}\n" + show + "func get(u *user) *user { return u }\n",
			"*type:main.user", "main.main main.show", "main.main main.show", "", ""},
		{"tag",
			"type user struct{ Name string; Age int }\n" + show,
			"type user struct{ Name string `json:\"name\"`; Age int }\n" + show,
			"type:main.user", "", "", "", ""},
		{"another name",
			"type user struct{ Name string; Age int }\n" + show,
			"type user struct{ Name string; Years int }\n" + show,
			"type:main.user", "", "", "", ""},
		{"swapped names",
			"type user struct{ Name, Mail string }\nfunc show(u *user) string { sink = *u; return \"\" }\n",
			"type user struct{ Mail, Name string }\nfunc show(u *user) string { sink = *u; return \"\" }\n",
			"*type:main.user", "main.main main.show", "main.main main.show", "", ""},
		{"a pointer where a number was",
			"type user struct{ Name string; P uintptr }\nfunc show(u *user) string { v := *u; sink = nil; return v.Name }\n",
			"type user struct{ Name string; P *int }\nfunc show(u *user) string { v := *u; sink = nil; return v.Name }\n",
			"*type:main.user", "main.main", "main.main", "", ""},
		{"what has one in it",
			"type user struct{ Name string }\ntype pair struct{ a, b user }\ntype pairs map[int]pair\ntype all []user\nvar ps pairs\n" + show + "func f(p pair) any { sink = [2]user{p.a, p.b}; sink = all(nil); sink = ps; return &p }\n",
			"type user struct{ Name string; Age int }\ntype pair struct{ a, b user }\ntype pairs map[int]pair\ntype all []user\nvar ps pairs\n" + show + "func f(p pair) any { sink = [2]user{p.a, p.b}; sink = all(nil); sink = ps; return &p }\n",
			"*type:[2]main.user *type:main.pair *type:main.pairs *type:main.user",
			"main.f main.main main.show", "main.f main.main main.show", "main.f", ""},
		{"only a closure",
			"type user struct{ Name string }\n" + show + "func f() func() any { return func() any { return &user{} } }\n",
			"type user struct{ Name string; Age int }\n" + show + "func f() func() any { return func() any { return &user{} } }\n",
			"*type:main.user", "main.f main.f.func1 main.main main.show", "main.f.func1 main.main main.show", "", ""},
		{"not a struct",
			"type user struct{ Name string }\ntype id int\n" + show + "func f() any { return id(1) }\n",
			"type user struct{ Name string }\ntype id int8\n" + show + "func f() any { return id(1) }\n",
			"", "?", "?", "", "type changed (not supported): main.id"},
		{"an array of another length",
			"type user struct{ Name string }\ntype id [2]int\n" + show + "func f() any { return id{} }\n",
			"type user struct{ Name string }\ntype id [3]int\n" + show + "func f() any { return id{} }\n",
			"*type:main.id", "main.f", "main.f", "", "type changed (not supported): main.id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := comparedStructs(t, tc.before, tc.after)
			var layouts []string
			for _, l := range res.Layouts {
				if strings.HasPrefix(l.Name, "type:noalg.") || strings.Contains(l.Name, "map") || strings.Contains(l.Name, "[8]") {
					continue // the compiler's own, which depend on the version
				}
				mark := ""
				if l.Relaid {
					mark = "*"
				}
				layouts = append(layouts, mark+l.Name)
			}
			slices.Sort(layouts)
			outdated := slices.DeleteFunc(res.Outdated, comparison) // named after the layout from Go 1.26
			for _, c := range []struct {
				what      string
				got, want string
			}{
				{"layouts", strings.Join(layouts, " "), tc.layouts}, {"changed", strings.Join(slices.DeleteFunc(res.Changed, comparison), " "), tc.changed},
				{"outdated", strings.Join(outdated, " "), tc.outdated}, {"resized", strings.Join(res.Resized, " "), tc.resized},
				{"warnings", strings.Join(res.Warnings, "; "), tc.warnings},
			} {
				if c.got != c.want && c.want != "?" {
					t.Errorf("%s: %q\nwant %q", c.what, c.got, c.want)
				}
			}
		})
	}
}

func TestStructsIn(t *testing.T) {
	dir := t.TempDir()
	lib := compilePkg(t, dir, "lib", "example.com/lib.v1", "package lib\n\ntype T struct{ A, B string }\n\ntype Box[E any] struct{ E E }\n")
	const src = `package main

import "example.com/lib.v1"

type T struct { A string; n int }
type C struct { p int; t T }
type plain struct { p *T; m map[string]T; s []T; f func(T) T }

var zero T
var in = []C{{}}
var made = newC()
var ptr = &lib.T{A: "x"}
var list = []*T{{A: "x"}}
var none map[string]plain

func newC() *C { return &C{} }
func main() {
	go func() { println(none["a"].p.A) }()
	go func() { t := none["a"].s[0]; println(t.n) }()
}
func pointer(p *T) *string { p.n++; return &p.A }
func method(p *T) { p.get() }
func (t T) get() {}
func result() (int, lib.T) { return 0, *ptr }
func box() { var b lib.Box[lib.T]; _ = &b }
func generic[E any](e E) {}
func instance(p *lib.T) { generic[*lib.T](p) }
func instance2(p *lib.T) { generic(*p) }
func unused() { _ = none }
`
	file := filepath.Join(dir, "x.go")
	uses, err := StructsIn(map[string][]byte{file: []byte(src)}, "main", map[string]string{"example.com/lib.v1": lib.File},
		map[string]bool{"main.T": true, "example.com/lib%2ev1.T": true})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(src, "\n")
	var use, sigs []string
	for i := range lines {
		at := fmt.Sprintf("%s:%d", filepath.ToSlash(file), i+1)
		text := strings.TrimSpace(lines[i])
		if j := strings.Index(text, "{"); j > 0 {
			text = text[:j-1]
		}
		if uses.At[at] {
			use = append(use, text)
		}
		if uses.Signatures[at] {
			sigs = append(sigs, text)
		}
	}
	if got, want := strings.Join(use, "\n"), `func newC() *C
go func()
func method(p *T)
func (t T) get()
func result() (int, lib.T)
func box()
func instance2(p *lib.T)`; got != want {
		t.Errorf("used in\n%s\nwant\n%s", got, want)
	}
	if got, want := strings.Join(sigs, "\n"), "func (t T) get()\nfunc result() (int, lib.T)"; got != want {
		t.Errorf("in the signatures of\n%s\nwant\n%s", got, want)
	}
	if got := strings.Join(uses.Vars, " "); got != "zero in ptr list" {
		t.Errorf("variables: %s", got)
	}
	if len(uses.Hidden) > 0 {
		t.Errorf("hidden: %q", uses.Hidden)
	}
	if _, err := StructsIn(map[string][]byte{file: []byte("package main\n\nimport _ \"nowhere\"\n")}, "main", nil, nil); err == nil {
		t.Error("no error for an import that can't be read")
	}
}

func TestRawNames(t *testing.T) {
	got := RawNames(map[string][]byte{
		"a.go": []byte("package p\n\nimport \"unsafe\"\n\nvar x = (*T)(unsafe.Pointer(y))\n"),
		"b.go": []byte("package p\n\nimport u \"unsafe\"\n\nvar z = u.Sizeof(v)\n"),
		"c.go": []byte("package p\n\nimport \"unsafe\"\n\nvar size = unsafe.Sizeof(S{})\n"),
		"d.go": []byte("package p\n\n// unsafe.Pointer\nvar other W\n"),
	})
	if want := "Pointer Sizeof T p u unsafe v x y z"; strings.Join(got, " ") != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestHiddenStructs(t *testing.T) {
	for _, tc := range []struct{ decl, want string }{
		{"type T struct{ a, b int }\nvar x *T", ""},
		{"type T struct{ a, b int }\nfunc f() { _ = append([]T(nil), T{}) }", "slice of p.T"},
		{"type T struct{ a, b int }\ntype C struct { ts []T }\nvar x *C", "slice of p.T"},
		{"type T struct{ a, b int; s string }\nfunc f() { _ = append([]T(nil), T{}) }", ""},
		{"type T struct{ a, b int }\nvar x chan [2]T", ""},
		{"type T struct{ a int }\nvar x *T", "too small to find: p.T"},
		{"type T struct{ a string }\nvar x *T", ""},
		{"type T struct{ a [1][]byte }\nvar x *T", ""},
		{"type T struct{ a string }\nfunc (t *T) M() {}\nvar x *T", ""},
		{"type T struct{ a string }\nfunc (t T) M() {}\nvar x *T", "too small to find: p.T"},
		{"type T[E any] struct{ a E }\nvar x *T[string]", ""},
		{"type T[E any] struct{ a E }\nfunc f[E any]() any { return new(T[E]) }", "too small to find: p.T[E]"},
		{"type T[E any] struct{ a []E; b E; n int }\nfunc f[E any]() any { return new(T[E]) }", ""},
		{"type T struct{ a *int }\nvar x *T", ""},
		{"import \"unsafe\"\ntype T struct{ a, b int }\ntype P *P\nfunc f(p unsafe.Pointer) { _ = P(p) }", ""},
		{"type T struct{}\nvar x *T", "too small to find: p.T"},
		{"import \"unsafe\"\ntype T struct{ a, b int }\nfunc f(p unsafe.Pointer) { _ = (*T)(p) }", "made with unsafe may be outside the heap: p.T"},
		{"import \"unsafe\"\ntype T struct{ a, b int; s string }\ntype C struct{ t T }\nfunc f(p []byte) { _ = *(*[1 << 10]C)(unsafe.Pointer(&p[0])) }", "made with unsafe may be outside the heap: [1024]p.C"},
		{"import \"unsafe\"\ntype T struct{ a, b int; s string }\ntype list []T\nvar x = *(*list)(unsafe.Pointer(new([3]int)))", "made with unsafe may be outside the heap: p.T"},
		{"import \"unsafe\"\ntype T struct{ a, b int }\ntype C struct{ t *T }\nfunc f(p unsafe.Pointer, t *T) { _, _, _ = (*C)(p), uintptr(p), unsafe.Pointer(t) }", ""},
	} {
		uses, err := StructsIn(map[string][]byte{"p.go": []byte("package p\n\n" + tc.decl)}, "p", nil, map[string]bool{"p.T": true})
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(uses.Hidden, "; ")
		if tc.want == "" && got != "" || !strings.HasSuffix(got, tc.want) {
			t.Errorf("%s: %q, want %q", tc.decl, got, tc.want)
		}
	}
}

func TestMethodOf(t *testing.T) {
	types := map[string]bool{"main.T": true, "main.Page": true}
	for name, want := range map[string]bool{
		"main.T.f": true, "main.(*T).f": false, "main.Tx.f": false, "main.f": false, "main.Page[main.T].f": true, "main.Page[go.shape.string].f": true,
		"main.(*Page[main.T]).f": false, "main.Pages[main.T].f": false,
	} {
		if got := methodOf(name, types); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestInstanceFor(t *testing.T) {
	types := map[string]bool{"main.T": true, "example.com/lib%2ev1.U": true}
	for name, want := range map[string]bool{
		"main.f": false, "main.T.f": false, "main.f[main.T]": true, "main.f[int,main.T]": true, "main.f[[]main.T]": true, "main.f[map[string]*main.T]": true,
		"main.f[main.Tx]": false, "main.f[main.T[int]]": true, "main.f[xmain.T]": false, "main.f[main.Tx,main.T]": true, "main.(*B[main.T]).Get": true, "main.f[main.T]-fm": true,
		"main.f[example.com/lib%2ev1.U].func1": true, "main.f[go.shape.struct { A int }]": false, "main.f[func(main.T) int]": true,
	} {
		if got := instanceFor(name, types); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestMethodNames(t *testing.T) {
	got := MethodNames(map[string][]byte{"a.go": []byte(`package a
type A struct{ s string }
func (a A) M() {}
type B struct{ s string }
func (b *B) M() {}
type C struct{ A }
type D[T any] struct{ s []T }
func (D[T]) M() {}
`)})
	if want := []string{"A", "C", "D"}; !slices.Equal(got, want) {
		t.Errorf("types that may have methods: %q, want %q", got, want)
	}
}

func TestAddTypeNames(t *testing.T) {
	refs := map[string]map[string]bool{}
	AddTypeNames(refs, map[string][]byte{"a.go": []byte(`package a
type A = lib.Box[string]
type P *T
type S struct { name T; p *U; list []V; more [2]W; in struct{ x X } }
`)})
	for name, want := range map[string]string{"A": "Box lib string", "P": "T", "S": "T W X"} {
		if got := strings.Join(slices.Sorted(maps.Keys(refs[name])), " "); got != want {
			t.Errorf("%s mentions %q, want %q", name, got, want)
		}
	}
}
