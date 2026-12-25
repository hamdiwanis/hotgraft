package diff

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// types has a type of each kind that can get methods from T.
const types = `package main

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
	was := compile(t, dir, "a", types)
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
			now := compile(t, dir, "b", types+tc.add)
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
	syms, err := readSymbols(compile(t, t.TempDir(), "a", types).File, "main")
	if err != nil {
		t.Fatal(err)
	}
	if m := methods(syms["type:*main.wrap"], syms); m["reflect.common"] == "" || m["Kind"] != "func() reflect.Kind" {
		t.Errorf("*wrap has the methods %v", m)
	}
}

func TestReadDynamic(t *testing.T) {
	d, err := ReadDynamic(compile(t, t.TempDir(), "a", types+`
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
