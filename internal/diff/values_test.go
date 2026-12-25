package diff

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// TestValues changes initial values: which ones can be set, and whether the
// new value may be too short for code that knows the old one.
func TestValues(t *testing.T) {
	const decls = `package main

type T struct {
	name string
	list []int
	next *T
	any  any
	f    func() int
}

func one() int { return 1 }

func two() int { return 2 }

var other = T{name: "other"}

func main() { println(one(), two(), &other, &v) }

`
	const (
		set     = "set"
		shrinks = "shrinks"
		shared  = "shrinks, shared"
		restart = "restart"
	)
	for _, tc := range []struct{ before, after, want string }{
		{"1", "2", set},
		{"2", "1", set}, // a number is not a length
		{"0", "1", set},
		{"1", "0", set},
		{"1.5", "2.5", set},
		{"false", "true", set},
		{"[...]int{1, 2}", "[...]int{2, 1}", set},
		{`"a"`, `"b"`, set},
		{`"a"`, `"ab"`, set},
		{`"ab"`, `"a"`, shrinks},
		{`"a"`, `""`, shrinks},
		{`""`, `"a"`, set},
		{"[]int{1}", "[]int{2}", set},
		{"[]int{1}", "[]int{1, 2}", set},
		{"[]int{1, 2}", "[]int{1}", shrinks},
		{"[]int{1}", "[]int{}", shrinks},
		{"[]int{1}", "[]int(nil)", shrinks},
		{"[]int(nil)", "[]int{1}", set},
		{`[]string{"a", "b"}`, `[]string{"a", "bc"}`, set},
		{`[]string{"a", "bc"}`, `[]string{"a", "b"}`, shrinks},
		{`[]byte("ab")`, `[]byte("cd")`, set},
		{"&T{}", "&T{list: []int{1}}", set},
		{"&T{list: []int{1}}", "&T{}", shared},
		{"T{next: &T{next: &T{}}}", "T{next: &T{next: &T{list: []int{1}}}}", set},
		{"T{next: &T{next: &T{}}}", "T{next: &T{}}", shared},
		{"T{next: &T{}}", "T{}", shrinks},
		{"&other", "&T{}", set},
		{`&T{name: "a"}`, `&T{name: "b"}`, set},
		{`&T{name: "ab"}`, `&T{name: "a"}`, shared},
		{`[]*T{{name: "ab"}}`, `[]*T{{name: "a"}}`, shrinks},
		{`&T{next: &T{list: []int{1, 2}}}`, `&T{next: &T{list: []int{1}}}`, shared},
		{`&struct{p *T; n int}{&other, 2}`, `&struct{p *T; n int}{&other, 1}`, shared}, // could be a slice of other
		{`&struct{p *T; n int}{&T{}, 2}`, `&struct{p *T; n int}{&T{}, 1}`, set},
		{`[]any{&T{name: "a"}, T{}}`, `[]any{&T{name: "b"}, T{}}`, set},
		{"T{any: 1}", "T{any: 2}", set},
		{"T{any: 1}", `T{any: "a"}`, shrinks},
		{"T{any: 1}", "T{}", shrinks},
		{"T{f: one}", "T{f: two}", set},
		{"T{f: one}", "T{f: func() int { return 3 }}", set},
		{"T{f: one}", "T{}", shrinks},
		{"map[int]int{1: 1}", "map[int]int{1: 2}", restart},
		{"1", "one()", restart},
		{"one()", "1", restart},
		{"[]int{1, 2}", "[]int{1, one()}", restart},
		{"[]int{1, one()}", "[]int{2, one()}", restart},
		{"1", "1.5", restart},
		{"[...]int{1}", "[...]int{1, 2}", restart},
	} {
		r := objects(t, "main", decls+"var v = "+tc.before, decls+"var v = "+tc.after)
		got := restart
		if len(r.Warnings) == 0 {
			got = "nothing"
			if len(r.Values) == 1 && r.Values[0].Name == "main.v" && len(r.Changed) == 0 {
				got = set
				if r.Values[0].Shrinks {
					got = shrinks
				}
				if r.Values[0].Shared() {
					got = shared
				}
			}
		}
		if got != tc.want {
			t.Errorf("%s to %s: %s, want %s (changed %q, warnings %q)", tc.before, tc.after, got, tc.want, r.Changed, r.Warnings)
		}
	}
}

// TestValueImage checks how an old value is described to the agent.
func TestValueImage(t *testing.T) {
	src := func(n int) string {
		return fmt.Sprintf("package main\n\ntype T struct {\n\tn int\n\ts string\n\tl []*int\n\ta any\n\tf func()\n}\n\nvar x [2]int\n\nvar v = T{%d, \"abc\", []*int{nil, &x[1]}, 7, f}\n\nfunc f() {}\n\nfunc main() { println(&v) }\n", n)
	}
	r := objects(t, "main", src(5), src(6))
	if len(r.Values) != 1 || len(r.Warnings) > 0 {
		t.Fatalf("values %v, warnings %q", r.Values, r.Warnings)
	}
	b := r.Values[0].Old
	if len(b) != 4 || len(b[0].Data) != 72 || b[0].Data[0] != 5 || b[0].Data[16] != 3 || string(b[1].Data) != "abc" || len(b[2].Data) != 16 || b[3].Data[0] != 7 {
		t.Fatalf("blocks: %v", b)
	}
	want := []proto.Ref{{Off: 8, Block: 1}, {Off: 24, Block: 2, Keep: true, Same: true}, {Off: 48, Sym: "type:int"}, {Off: 56, Block: 3}, {Off: 64, Func: "main.f"}}
	if fmt.Sprint(b[0].Refs) != fmt.Sprint(want) || fmt.Sprint(b[2].Refs) != fmt.Sprint([]proto.Ref{{Off: 8, Sym: "main.x", Add: 8}}) {
		t.Errorf("refs: %v and %v, want %v", b[0].Refs, b[2].Refs, want)
	}
}

// TestStartup asks which variables startup code may use.
func TestStartup(t *testing.T) {
	const src = `package main

type num int

func (n num) String() string { return names[n] }

type other int

func (o other) String() string { return unused[o] }

var (
	direct  = 1
	called  = 2
	value   = 3
	inTable = 4
	names   = []string{"a"}
	unused  = []string{"a"}
	pointed = []int{1}
	copied  = []int{1}
	late    = 5
	started = 6

	table   = []func() int{func() int { return inTable }}
	pointer = &pointed
	sum     = direct + calls() + use(func() int { return value }) + table[0]() + len(text(num(0))) + (*pointer)[0]
	rows    = [][]int{copied, {sum}}
)

type stringer interface{ String() string }

func use(f func() int) int { return f() }

func text(s stringer) string { return s.String() }

func calls() int { return called }

func init() { go func() { println(started) }() }

func handler() { println(late, unused, other(1).String()) }

func main() { handler(); println(sum, rows) }
`
	dir := t.TempDir()
	o := compile(t, dir, "a", src)
	s, err := NewStartup(map[string]string{"main": o.File})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"direct": "main.init", "called": "main.init", "value": "main.init", "inTable": "main.init", "names": "main.init", "pointed": "main.init",
		"copied": "main.init", "started": "main.init.0", "late": "", "unused": "",
	} {
		by, ok := s.Uses(Value{Value: proto.Value{Name: "main." + name}})
		if ok != (want != "") || want == "main.init.0" && by != want {
			t.Errorf("%s: used by %q (%v), want %q", name, by, ok, want)
		}
	}

	// What else ran once.
	if s, err = NewStartup(map[string]string{"main": o.File}, "main.handler"); err != nil {
		t.Fatal(err)
	}
	if by, ok := s.Uses(Value{Value: proto.Value{Name: "main.late"}}); !ok || by != "main.handler" {
		t.Errorf("late, with handler: used by %q (%v)", by, ok)
	}

	// A variable of another package, and what the compiler made for a value.
	lib := compilePkg(t, dir, "lib", "example.com/lib", "package lib\n\nvar V = 1\n\nvar W = V\n\nvar L = []int{1, f()}\n\nfunc f() int { return 2 }\n\nfunc F() {}\n")
	if s, err = NewStartup(map[string]string{"example.com/lib": lib.File}); err != nil {
		t.Fatal(err)
	}
	if by, ok := s.Uses(Value{Value: proto.Value{Name: "example.com/lib.X"}, data: []string{"example.com/lib..stmp_0"}}); !ok || by != "example.com/lib.init" {
		t.Errorf("data that init fills: used by %q (%v)", by, ok)
	}
}

// TestPointers asks to which variables code has a pointer.
func TestPointers(t *testing.T) {
	const src = `package p

type T struct{ a [2]int; s string }

func (t *T) set() {}

func f() {
	_ = &x
	_ = &y.a[1]
	_ = arr[:1]
	_ = slice[:1]
	_ = &slice2[1]
	t.set()
	u.v.set()
	w.run()
	pkg.Exported.set()
	_ = &pkg.Other
	_, _ = plain.a, plain.s
	g := t.set
	(&(par)).set()
}
`
	file := filepath.Join(t.TempDir(), "p.go")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := PointersIn([]string{file})
	if err != nil {
		t.Fatal(err)
	}
	all := Pointers{}
	all.Merge(p)
	for name, want := range map[string]bool{
		"x int": true, "y T": true, "arr [2]int": true, "slice []int": false, "slice2 []int": false, "slice []int again": false, "t T": true, "u U": true,
		"Exported T": true, "Other string": true, "plain T": false, "par T": true, "none T": false,
	} {
		name, typ, _ := strings.Cut(name, " ")
		if got := all.To(Value{Value: proto.Value{Name: "example.com/p." + name}, typ: "type:" + typ}); got != want {
			t.Errorf("a pointer to %s: %v, want %v", name, got, want)
		}
	}
}

// TestPointersToElements asks which variables may be in a pointer to an
// element.
func TestPointersToElements(t *testing.T) {
	const src = `package p

var list, table, shadowed, passed, plain, header []T

func f(passed []T) {
	for i := range table {
		_ = &table[i]
	}
	_ = &list[0].f[1]
	_ = &(conf.rows)[0].name
	_ = &lib.Rows[0]
	_ = &plain
	_, _ = plain[1], header[:1]
	shadowed := passed
	_, _ = &passed[0], &shadowed[0]
	_ = &one.field
}
`
	file := filepath.Join(t.TempDir(), "p.go")
	if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := PointersIn([]string{file})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"table": true, "list": true, "conf": true, "Rows": true, "f": true, "name": false, "plain": false, "header": false, "passed": false, "shadowed": false, "one": false} {
		if got := p.ToElement(Value{Value: proto.Value{Name: "example.com/p." + name}}); got != want {
			t.Errorf("a pointer to an element of %s: %v, want %v", name, got, want)
		}
	}
}

// TestValueSlices checks which slices stay when something else changes.
func TestValueSlices(t *testing.T) {
	const decls = "package main\n\ntype T struct {\n\tn    int\n\ts    string\n\tlist []string\n\traw  []byte\n\tnext []*T\n\tany  any\n}\n\nfunc main() { println(&v) }\n\nvar v = "
	for _, tc := range []struct {
		before, after string
		kept          int
		moved         bool
	}{
		{`T{1, "a", nil, nil, nil, 1}`, `T{2, "ab", nil, nil, nil, 2}`, 0, false},
		{`T{n: 1, list: []string{"a", "b"}, raw: []byte("ab")}`, `T{n: 2, list: []string{"a", "b"}, raw: []byte("ab")}`, 2, false},
		{`T{n: 1, list: []string{"a", "b"}, raw: []byte("ab")}`, `T{n: 1, list: []string{"a", "c"}, raw: []byte("ab")}`, 1, true},
		{`T{list: []string{"a", "b"}, raw: []byte("ab")}`, `T{list: []string{"a", "b", "c"}, raw: []byte("ac")}`, 0, true},
		{`T{n: 1, next: []*T{{n: 1, list: []string{"a"}}}}`, `T{n: 2, next: []*T{{n: 1, list: []string{"a"}}}}`, 3, false},
		{`T{n: 1, next: []*T{{n: 1, list: []string{"a"}}}}`, `T{n: 2, next: []*T{{n: 1, list: []string{"b"}}}}`, 0, true},
		{`T{n: 1, next: []*T{{n: 1, any: 1}}}`, `T{n: 2, next: []*T{{n: 1, any: 2}}}`, 0, true},
		{`T{n: 1, any: []int{1}}`, `T{n: 2, any: []int{1}}`, 0, true}, // read-only in an interface
		{`T{n: 1, any: &T{any: []int{1}}}`, `T{n: 2, any: &T{any: []int{1}}}`, 1, false},
		{`&[2][]string{{"a"}, {"b"}}`, `&[2][]string{{"a"}, {"c"}}`, 2, true},
		{`&[3]int{1, 2, 3}`, `&[3]int{1, 2, 4}`, 1, false}, // no slice
		{`[]*[3]int{{1, 2, 3}, {4, 5, 6}}`, `[]*[3]int{{1, 2, 3}, {4, 5, 7}}`, 0, true},
		{`T{n: 1, list: []string{}}`, `T{n: 2, list: []string{"a"}}`, 0, false},
		{`&T{n: 1, list: []string{"a"}}`, `&T{n: 2, list: []string{"a"}}`, 2, false},
		{`&T{n: 1, list: []string{"a"}}`, `&T{n: 1, list: []string{"b"}}`, 1, true},
	} {
		r := objects(t, "main", decls+tc.before, decls+tc.after)
		if len(r.Values) != 1 || len(r.Warnings) > 0 {
			t.Fatalf("%s: %v, %q", tc.before, r.Values, r.Warnings)
		}
		kept := 0
		for _, b := range r.Values[0].Old {
			for _, ref := range b.Refs {
				if ref.Keep {
					kept++
				}
			}
		}
		if kept != tc.kept || r.Values[0].Moved() != tc.moved {
			t.Errorf("%s to %s: %d kept, moved %v, want %d, %v", tc.before, tc.after, kept, r.Values[0].Moved(), tc.kept, tc.moved)
		}
	}
}

// TestValueHolders changes objects that two variables point to.
func TestValueHolders(t *testing.T) {
	for _, tc := range []struct {
		before, after string
		want          string
	}{
		{"a = &T{1}; var b = a", "a = &T{2}; var b = a", "main.a main.b"},
		{"a = &T{1}; var b = &T{1}", "a = &T{2}; var b = &T{1}", "main.a"},
		{"a = &T{1}; var b = &T{1}", "a = &T{2}; var b = &T{2}", "main.a main.b"},
		{"a = &T{1}; var b = a", "a = &T{2}; var b = &T{1}", "restart"}, // both have the same object now
		{"a = &T{1}; var b = &T{1}", "a = &T{2}; var b = a", "restart"},
	} {
		const decls = "package main\n\ntype T struct{ n int }\n\nfunc main() { println(a, b) }\n\nvar "
		r := objects(t, "main", decls+tc.before, decls+tc.after)
		var names []string
		for _, v := range r.Values {
			names = append(names, v.Name)
		}
		got := strings.Join(names, " ")
		if len(r.Warnings) > 0 {
			got = "restart"
		}
		if got != tc.want {
			t.Errorf("%s to %s: %s, want %s", tc.before, tc.after, got, tc.want)
		}
	}
}

// TestValueKeep checks which pointers stay when a value changes.
func TestValueKeep(t *testing.T) {
	src := func(n int) string {
		return strings.ReplaceAll(`package main

type T struct {
	n    int
	next *T
	any  any
	list []*T
}

func (t *T) get() int { return t.n }

var other T

var v = &T{N, &T{n: N}, &T{n: N}, []*T{{n: N}}}

var w = T{any: T{n: N}, next: &other}

var x interface{ get() int } = &T{n: N}

func main() { println(v, &w, x.get()) }
`, "N", fmt.Sprint(n))
	}
	r := objects(t, "main", src(5), src(6))
	got := ""
	for _, v := range r.Values {
		got += v.Name
		for i, b := range v.Old {
			for _, ref := range b.Refs {
				if ref.Keep {
					got += fmt.Sprintf(" %d+%d", i, ref.Off)
				}
			}
		}
		got += "\n"
	}
	// v's object, and two in that; nothing in w; what x holds. v's list changes.
	if want := "main.v 0+0 1+8 1+24\nmain.w\nmain.x 0+8\n"; got != want {
		t.Errorf("kept:\n%swant:\n%s", got, want)
	}
}
