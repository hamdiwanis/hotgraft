package diff

import (
	"go/build"
	"maps"
	"slices"
	"strings"
	"testing"
)

// typesProg has a type of each kind that can get methods from T.
const typesProg = `package main

import (
	"fmt"
	"reflect"
)

type T struct{ n int }

func (t *T) Keep() int { return t.n }

type Box[E any] struct{ e E }

func (b *Box[E]) Get() E { return b.e }

type wrap struct{ reflect.Type }

type runner interface {
	run()
	Stop() error
}

var all = []any{&T{}, struct{ *T }{}, &Box[string]{}, &wrap{}}

func main() {
	_, ok := all[0].(runner)
	fmt.Println(all, ok, all[1].(interface{ Keep() int }).Keep())
}
`

func TestMethodSets(t *testing.T) {
	dir := t.TempDir()
	was := compile(t, dir, "a", typesProg)
	for _, tc := range []struct {
		name, add string
		want      map[string]string // the new methods by type
	}{
		{"none", "func other() {}\n", map[string]string{}},
		{"exported", "func (t *T) String() string { return \"\" }\n",
			map[string]string{"*main.T": "String func() string", "struct { *main.T }": "String func() string", "*struct { *main.T }": "String func() string"}},
		{"unexported", "func (t *T) run() {}\n",
			map[string]string{"*main.T": "main.run func()", "struct { *main.T }": "main.run func()", "*struct { *main.T }": "main.run func()"}},
		{"generic", "func (b *Box[E]) Set(e E) error { return nil }\n",
			map[string]string{"*main.Box[string]": "Set func(string) error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := compile(t, dir, "b", typesProg+tc.add)
			added := func(from, to Object, more func(MethodSets) (Methods, Methods)) map[string]string {
				res, err := Objects(from, to, "main")
				if err != nil {
					t.Fatal(err)
				}
				// The dictionary of Box[string] changes as well.
				if len(res.Warnings) > 0 && tc.name != "generic" {
					t.Errorf("warnings: %q", res.Warnings)
				}
				got := map[string]string{}
				for typ, sets := range res.Methods {
					big, small := more(sets)
					for name, sig := range big {
						if small[name] == "" {
							got[typ] += name + " " + sig
						}
					}
				}
				return got
			}
			if got := added(was, now, func(s MethodSets) (Methods, Methods) { return s.New, s.Old }); !maps.Equal(got, tc.want) {
				t.Errorf("added: %v, want %v", got, tc.want)
			}
			if got := added(now, was, func(s MethodSets) (Methods, Methods) { return s.Old, s.New }); !maps.Equal(got, tc.want) {
				t.Errorf("removed: %v, want %v", got, tc.want)
			}
		})
	}
}

// TestValueMethods gives types of every kind methods with a value receiver, and
// takes them away. Whatever else changes about a type is still reported.
func TestValueMethods(t *testing.T) {
	const one, two = "func (t T) low() int { return 1 }\n", "func (t T) low() int { return 1 }\nfunc (t T) Up(x string) T { return t }\n"
	for kind, other := range map[string]string{
		"struct{ n int }": "struct{ n uint }", "struct{ N *T; M int }": "struct{ N *T; M int `json:\"m\"` }", "struct{}": "struct{ _ int }",
		"int": "uint", "map[string]T": "map[string]*T", "func(T, int) T": "func(T, int)", "[]T": "[]*T", "[2]string": "[3]string", "chan T": "<-chan T",
	} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			// The first two do not use the type.
			src := func(typ, use, methods string) string {
				return "package main\n\ntype T " + typ + "\n\nvar sink any\n\nfunc main() { " + use + " }\n\n" + methods
			}
			const use = "var t T; sink = t"
			sets := []struct {
				o     Object
				names []string
			}{
				{compile(t, dir, "none", src(kind, "", "")), nil},
				{compile(t, dir, "one", src(kind, "", one)), []string{"main.low"}},
				{compile(t, dir, "two", src(kind, use, two)), []string{"Up", "main.low"}},
			}
			for i, a := range sets {
				for j, b := range sets {
					res, err := Objects(a.o, b.o, "main")
					if err != nil {
						t.Fatal(err)
					}
					if len(res.Warnings) > 0 {
						t.Errorf("%d to %d methods: warnings %q", i, j, res.Warnings)
					}
					s, ok := res.Methods["main.T"]
					if ok != (i != j) || ok && (!slices.Equal(slices.Sorted(maps.Keys(s.Old)), a.names) || !slices.Equal(slices.Sorted(maps.Keys(s.New)), b.names)) {
						t.Errorf("%d to %d methods: %v", i, j, s)
					}
				}
			}
			for _, methods := range []string{"", two} {
				res, err := Objects(sets[1].o, compile(t, dir, "other", src(other, use, methods)), "main")
				if err != nil {
					t.Fatal(err)
				}
				if want := "type changed (not supported): main.T"; !slices.Contains(res.Warnings, want) {
					t.Errorf("%s: warnings %q, want %q", other, res.Warnings, want)
				}
			}
		})
	}
}

// TestPromotedMethods gives types that have a method from an embedded field one
// of their own, and takes it away: the descriptors that the process has must
// lead to the new one, or be reported.
func TestPromotedMethods(t *testing.T) {
	const decls = `package main

type U struct{ n int }

func (u U) F() int { return u.n }

type T struct{ U }

type S struct{ T }

var all = []any{U{}, T{}, S{}, struct{ S }{}, &struct{ S }{}}

func main() { println(len(all)) }

`
	shared := slices.Contains(build.Default.ReleaseTags, "go1.28") // the wrappers of pointer types
	for _, tc := range []struct {
		own   string
		moved []string // from Go 1.28 on
	}{
		{"func (s S) F() int { return 5 }\n", []string{"*main.S", "*struct { main.S }", "main.S", "struct { main.S }"}},
		{"func (t T) F() int { return 5 }\n", []string{"*main.S", "*main.T", "*struct { main.S }", "main.S", "main.T", "struct { main.S }"}},
	} {
		p := newProgram(t, decls)
		for i, src := range []string{decls + tc.own, decls} {
			res := p.save(src).res
			if len(res.Warnings) > 0 {
				t.Errorf("warnings: %q", res.Warnings)
			}
			// By name: what the descriptors before the save have for F.
			patched := map[string]bool{}
			for _, f := range slices.Concat(res.Changed, res.Wrappers) {
				patched[f] = true
			}
			for _, typ := range tc.moved {
				moved := slices.Equal(res.Methods[typ].Moved, []string{"F"})
				f := strings.TrimPrefix(MethodSymbol(typ, "F"), "go:")
				if strings.Contains(typ, "struct {") {
					f = "go:" + typ + ".F"
					if typ[0] == '*' {
						f = "go:(" + typ + ").F"
					}
				}
				if !shared && (moved || !patched[f]) || shared && !moved {
					t.Errorf("save %d of %q: %s: moved %v, %s patched %v", i, tc.own, typ, moved, f, patched[f])
				}
			}
			if t.Failed() {
				t.Fatalf("changed %q, wrappers %q, methods %v", res.Changed, res.Wrappers, res.Methods)
			}
		}
		// The code before called the method of U.
		if f := "main.S.F"; !p.past.Calls[f]["main.U.F"] {
			t.Errorf("past calls of %s: %v", f, p.past.Calls[f])
		}
	}
}

// TestMethodsGone removes types and methods. When they are back, the process
// still has them as they were.
func TestMethodsGone(t *testing.T) {
	const head, typ = "package main\n\nvar sink any\n\nfunc main() { H() }\n\n", "type T struct{ n int }\nfunc H() { sink = &T{1} }\n"
	for _, recv := range []string{"T", "*T"} {
		p := newProgram(t, head+typ)
		p.save(head + "func H() {}\n")
		p.save(head + "func H() { println(1) }\n")
		res := p.save(head + typ + "func (t " + recv + ") String() string { return \"T\" }\n").res
		if s := res.Methods["*main.T"]; s.New["String"] == "" || s.Old["String"] != "" {
			t.Errorf("(%s).String is new: %v", recv, res.Methods)
		}
	}
	const promoted = "type T struct{ n int }\ntype S struct{ T }\nfunc H() { sink = []any{S{}, &S{}} }\n"
	const f = "func (t T) F() int { return 1 }\n"
	p := newProgram(t, head+promoted+f)
	p.save(head + promoted)
	if res := p.save(head + promoted + f).res; len(res.Changed)+len(res.Wrappers) > 0 {
		t.Errorf("F is back as it was: changed %q, wrappers %q", res.Changed, res.Wrappers)
	}
	p.save(head + promoted)
	if res := p.save(head + promoted + "func (s S) F() int { return 2 }\n").res; !slices.Contains(res.Changed, "main.S.F") {
		t.Errorf("S has its own F: changed %q", res.Changed)
	}
}

// TestMethodAlias changes what an alias means in the signature of a method.
func TestMethodAlias(t *testing.T) {
	const src = "package main\n\ntype ids = []%s\n\ntype T struct{}\n\nfunc (t *T) All(x ids) int { return len(x) }\n\nfunc main() { println((&T{}).All(nil)) }\n"
	dir := t.TempDir()
	res, err := Objects(compile(t, dir, "a", strings.Replace(src, "%s", "int", 1)), compile(t, dir, "b", strings.Replace(src, "%s", "string", 1)), "main")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"signature changed (a type or constant in it did): main.(*T).All"}; !slices.Equal(res.Warnings, want) {
		t.Errorf("warnings = %q, want %q", res.Warnings, want)
	}
}

func TestMethodSymbol(t *testing.T) {
	for typ, want := range map[string]string{
		"*main.T":                         "main.(*T).M",
		"*example.com/a.b/c.T":            "example.com/a.b/c.(*T).M",
		"*lib.Box[example.com/app/x.Y]":   "lib.(*Box[example.com/app/x.Y]).M",
		"example.com/app/lib.Box[string]": "example.com/app/lib.Box[string].M",
		"struct { *example.com/x.T }":     "struct { *example.com/x.T }.M",
	} {
		if got := MethodSymbol(typ, "M"); got != want {
			t.Errorf("MethodSymbol(%q) = %q, want %q", typ, got, want)
		}
	}
	if got := MethodSymbol("*main.T", "example.com/a.b/c.m"); got != "main.(*T).m" {
		t.Errorf("MethodSymbol of a method that is not exported = %q", got)
	}
}

// TestForeignMethods checks how the unexported methods of another package are
// named.
func TestForeignMethods(t *testing.T) {
	syms, err := readSymbols(compile(t, t.TempDir(), "a", typesProg).File, "main")
	if err != nil {
		t.Fatal(err)
	}
	if m := methods(syms["type:*main.wrap"], syms); m["reflect.common"] == "" || m["Kind"] != "func() reflect.Kind" {
		t.Errorf("*wrap has the methods %v", m)
	}
}

func TestReadDynamic(t *testing.T) {
	d, err := ReadDynamic(compile(t, t.TempDir(), "a", typesProg+`
func find(name string) (any, any) {
	return reflect.ValueOf(all[0]).MethodByName(name), reflect.ValueOf(all[0]).MethodByName("Constant")
}

var _ = find
`).File)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]Methods{
		"main.runner":              {"Stop": "func() error", "main.run": "func()"},
		"interface { Keep() int }": {"Keep": "func() int"},
	} {
		if !maps.Equal(d.Interfaces[name], want) {
			t.Errorf("%s has the methods %v, want %v", name, d.Interfaces[name], want)
		}
	}
	if !slices.Equal(d.ByName, []string{"main.find"}) || !slices.Equal(d.Named, []string{"Constant"}) {
		t.Errorf("methods are looked up by any name in %v, and by the names %v; want main.find and Constant", d.ByName, d.Named)
	}
}
