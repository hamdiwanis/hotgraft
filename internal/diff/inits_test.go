package diff

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// withInits compiles src with the functions for its initial values.
func withInits(t *testing.T, dir, name, src, importcfg string) Compilation {
	t.Helper()
	const file = "/src/main.go"
	sources, inits, err := Initializers(map[string][]byte{file: []byte(src)}, "")
	if err != nil {
		t.Fatal(err)
	}
	return Compilation{compileWith(t, dir, name, "main", string(sources[file]), importcfg).File, inits}
}

func TestInitializers(t *testing.T) {
	const src = "\xef\xbb\xbf//go:build go1.21\n\npackage p\n\nvar a, b = 1, 2\n\nvar (\n\tc, _ = f()\n\t_    any = g(\n\t\t3) // x\n\td    int\n\t_, _ = f()\n)\n"
	out, inits, err := Initializers(map[string][]byte{"/x/p.go": []byte(src)}, "copies")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := fmt.Sprint(inits), "[{hotgraft__init_a [a]} {hotgraft__init_b [b]} {hotgraft__init_c___ [c _]} {hotgraft__init___1 [_]} {hotgraft__init___2 [_ _]}]"; got != want {
		t.Errorf("inits: %s\nwant %s", got, want)
	}
	want := "//line copies/p.go:1\n" + strings.TrimPrefix(src, "\xef\xbb\xbf") + `
func hotgraft__init_a() { a = /*line copies/p.go:5:12*/1
}

func hotgraft__init_b() { b = /*line copies/p.go:5:15*/2
}

func hotgraft__init_c___() { c, _ = /*line copies/p.go:8:9*/f()
}

func hotgraft__init___1() { var _ any = /*line copies/p.go:9:13*/g(
		3)
}

func hotgraft__init___2() { _, _ = /*line copies/p.go:12:9*/f()
}
`
	if got := string(out["/x/p.go"]); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	// A generated file: the positions are those in the file it was made from.
	out, _, err = Initializers(map[string][]byte{"/x/y.go": []byte("package p\n\n//line y.y:10\nvar a = 1\n")}, "copies")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(out["/x/y.go"]), "func hotgraft__init_a() { a = /*line y.y:10*/1\n}\n"; !strings.HasSuffix(got, want) {
		t.Errorf("got\n%s\nwant at the end\n%s", got, want)
	}
	for _, bad := range []string{"package p\n\nvar a = func() { type T int }\n", "package p\n\nvar a = \n"} {
		if _, _, err := Initializers(map[string][]byte{"/x/p.go": []byte(bad)}, ""); err == nil {
			t.Errorf("no error for %q", bad)
		}
	}
}

// TestNewInits compares the initialization before and after a change.
func TestNewInits(t *testing.T) {
	const decls = `package main

type T struct{ n int }

func mk(n int) *T { return &T{n} }

func two() (int, error) { return 2, nil }

func one2() int { return len(fs) }

func two2() int { return len(fs) + 1 }

func each(f ...func() int) (l []func() int) { return append(l, f...) }

func main() { println(old, zero, unset, len(fs)) }

var zero = 0

var unset int

`
	const base = "var old = mk(1)\n\nvar fs = each(func() int { return 1 })\n"
	for _, tc := range []struct{ name, before, after, want string }{
		{"one", "", "var a = mk(2)\n", "a"},
		{"dependencies first", "", "var a = b.n + zero\n\nvar b = mk(c)\n\nvar c = d()\n\nfunc d() int { return 3 }\n", "c b a"},
		{"two values", "", "var a, err = two()\n\nvar _, err2 = two()\n", "a+err err2"},
		{"static ones that they read", "", "var l = 3\n\nvar a = mk(l)\n", "l a"},
		{"closure", "", "var gs = each(func() int { return 2 }, func() int {\n\treturn func() int { return 3 }()\n})\n",
			"gs(func1=func2 func2=func3 func2.1=func3.1)"},
		{"closures of two on a line", "", "var g, h = each(func() int { return 2 }), each(func() int { return 3 })\n", "error: closures on the same line"},
		{"used in a closure only", "", "var k = 3\n\nvar gs = each(func() int { k++; return k })\n", "gs(func1=func2)"},
		{"another value of an old one", "var a = mk(1)\n", "var a = mk(2)\n\nvar b = mk(3)\n", "a* b"},
		{"an old one without a value before", "var a *T\n\nfunc use() { a = nil }\n", "var a = mk(2)\n\nvar b = mk(3)\n\nfunc use() { a = nil }\n", "a* b"},
		{"an old one is gone", "var a = mk(1)\n", "var b = mk(1)\n", "b main.hotgraft__init_a"},
		{"old ones in another order", "var a, b = mk(1), mk(2)\n", "var b = mk(2)\n\nvar a = mk(1)\n\nvar c = mk(3)\n", "c moved"},
		{"together with an old one", "var a = 1\n\nvar b = mk(a)\n", "var a, c = two()\n\nvar b = mk(a)\n", "error: main.a has a new value together with a new variable"},
		{"partly laid out", "var p = &T{two2()}\n", "var p = &T{two2()}\n\nvar a = &T{two2()}\n\nvar l = []*T{nil, mk(a.n), {4}}\n\nvar ptr = &a\n", "a l"},
		{"partly laid out, another part", "var p = &T{two2()}\n", "var p = &T{one2()}\n\nvar a = &T{two2()}\n", "p* a"},
		{"computed, was not", "var a = zero\n", "var a = mk(zero).n\n", "a*"},
		{"not computed, was", "var a = mk(zero).n\n", "var a = 5\n", "a*"},
		{"no value, was computed", "var a = mk(zero).n\n", "var a int\n", "error: main.a has no computed value any more"},
		{"read by another", "var l = 3\n\nvar a = mk(l)\n", "var l = 4\n\nvar a = mk(l)\n\nvar b = mk(1)\n", "l* b"},
		{"moved down", "var a = mk(1)\n\nvar b = mk(2)\n", "\n\nvar a = mk(1)\n\n// more\nvar b = mk(2)\n\nvar c = mk(2)\n", "c"},
		{"one of two large maps", "var a = map[int]string{0: \"a0\", 1: \"a1\", 2: \"a2\", 3: \"a3\", 4: \"a4\", 5: \"a5\", 6: \"a6\", 7: \"a7\", 8: \"a8\", 9: \"a9\", 10: \"a10\", 11: \"a11\", 12: \"a12\", 13: \"a13\", 14: \"a14\", 15: \"a15\", 16: \"a16\", 17: \"a17\", 18: \"a18\", 19: \"a19\", 20: \"a20\", 21: \"a21\", 22: \"a22\", 23: \"a23\", 24: \"a24\", 25: \"a25\", 26: \"a26\", 27: \"a27\", 28: \"a28\", 29: \"a29\", 30: \"a30\", 31: \"a31\", 32: \"a32\", 33: \"a33\", 34: \"a34\", 35: \"a35\", 36: \"a36\", 37: \"a37\", 38: \"a38\", 39: \"a39\"}\n\nvar b = map[int]string{0: \"b0\", 1: \"b1\", 2: \"b2\", 3: \"b3\", 4: \"b4\", 5: \"b5\", 6: \"b6\", 7: \"b7\", 8: \"b8\", 9: \"b9\", 10: \"b10\", 11: \"b11\", 12: \"b12\", 13: \"b13\", 14: \"b14\", 15: \"b15\", 16: \"b16\", 17: \"b17\", 18: \"b18\", 19: \"b19\", 20: \"b20\", 21: \"b21\", 22: \"b22\", 23: \"b23\", 24: \"b24\", 25: \"b25\", 26: \"b26\", 27: \"b27\", 28: \"b28\", 29: \"b29\", 30: \"b30\", 31: \"b31\", 32: \"b32\", 33: \"b33\", 34: \"b34\", 35: \"b35\", 36: \"b36\", 37: \"b37\", 38: \"b38\", 39: \"b39\", 40: \"b40\", 41: \"b41\", 42: \"b42\", 43: \"b43\", 44: \"b44\", 45: \"b45\", 46: \"b46\", 47: \"b47\", 48: \"b48\", 49: \"b49\"}\n", "var a = map[int]string{0: \"a0\", 1: \"a1\", 2: \"a2\", 3: \"a3\", 4: \"a4\", 5: \"a5\", 6: \"a6\", 7: \"a7\", 8: \"a8\", 9: \"a9\", 10: \"a10\", 11: \"a11\", 12: \"a12\", 13: \"a13\", 14: \"a14\", 15: \"a15\", 16: \"a16\", 17: \"a17\", 18: \"a18\", 19: \"a19\", 20: \"a20\", 21: \"a21\", 22: \"a22\", 23: \"a23\", 24: \"a24\", 25: \"a25\", 26: \"a26\", 27: \"a27\", 28: \"a28\", 29: \"a29\", 30: \"a30\", 31: \"a31\", 32: \"a32\", 33: \"a33\", 34: \"a34\", 35: \"a35\", 36: \"a36\", 37: \"a37\", 38: \"a38\", 39: \"a39\", 40: \"a40\"}\n\nvar b = map[int]string{0: \"b0\", 1: \"b1\", 2: \"b2\", 3: \"b3\", 4: \"b4\", 5: \"b5\", 6: \"b6\", 7: \"b7\", 8: \"b8\", 9: \"b9\", 10: \"b10\", 11: \"b11\", 12: \"b12\", 13: \"b13\", 14: \"b14\", 15: \"b15\", 16: \"b16\", 17: \"b17\", 18: \"b18\", 19: \"b19\", 20: \"b20\", 21: \"b21\", 22: \"b22\", 23: \"b23\", 24: \"b24\", 25: \"b25\", 26: \"b26\", 27: \"b27\", 28: \"b28\", 29: \"b29\", 30: \"b30\", 31: \"b31\", 32: \"b32\", 33: \"b33\", 34: \"b34\", 35: \"b35\", 36: \"b36\", 37: \"b37\", 38: \"b38\", 39: \"b39\", 40: \"b40\", 41: \"b41\", 42: \"b42\", 43: \"b43\", 44: \"b44\", 45: \"b45\", 46: \"b46\", 47: \"b47\", 48: \"b48\", 49: \"b49\"}\n", "a*"},
		{"blank", "var _ = mk(1)\n", "var _ = mk(1)\n\nvar a = mk(1)\n", "a"},
		{"another blank", "var _ = mk(1)\n", "var _ = mk(2)\n\nvar a = mk(1)\n", "error: a variable _ has another initial value"},
		{"new blank", "", "var _ = mk(2)\n\nvar a = mk(1)\n", "error: a variable _ has another initial value"},
		{"reads some without a value", "", "var e any\n\nvar a = mk(unset)\n\nvar b = e == any(a)\n", "a b unset unset e"},
		{"blank that does nothing", "", "var _ any = 1\n\nvar a = mk(1)\n", "a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			before, after := decls+base+tc.before, decls+base+tc.after
			d, err := Objects(compile(t, dir, "a", before), compile(t, dir, "b", after), "main")
			if err != nil {
				t.Fatal(err)
			}
			if !d.OnlyInit {
				t.Fatalf("other changes: %v", d.Warnings)
			}
			changes, err := NewInits(withInits(t, dir, "c", before, importcfg(t)), withInits(t, dir, "d", after, importcfg(t)), "main", d)
			var got []string
			var inits []proto.Init
			if err == nil {
				inits = changes.Run
			}
			for _, in := range inits {
				s := strings.ReplaceAll(strings.Join(in.Vars, "+"), "main.", "")
				if len(in.Again) > 0 {
					s += "*" // the program has it
				}
				var cs []string
				for _, c := range slices.Sorted(maps.Keys(in.Closures)) {
					cs = append(cs, strings.TrimPrefix(c, in.Func+".")+"="+strings.TrimPrefix(in.Closures[c], "main.init."))
				}
				if cs != nil {
					s += fmt.Sprint("(", strings.Join(cs, " "), ")")
				}
				got = append(got, s)
			}
			if len(inits) > 0 && inits[0].Unset != nil {
				got = append(got, "unset", strings.ReplaceAll(strings.Join(inits[0].Unset, " "), "main.", ""))
			}
			if err != nil {
				got = []string{"error: " + err.Error()}
			} else {
				if changes.moved {
					got = append(got, "moved")
				}
				got = append(got, changes.gone...)
			}
			if s := strings.Join(got, " "); s != tc.want && !(strings.HasPrefix(tc.want, "error: ") && strings.HasPrefix(s, tc.want)) {
				t.Errorf("got %s\nwant %s", s, tc.want)
			}
		})
	}
}

// TestCheckInits looks at what new initial values use.
func TestCheckInits(t *testing.T) {
	dir := t.TempDir()
	const lib = "package lib\n\nvar Table = []string{\"a\"}\n\nvar Set int\n\nvar Made = map[string]int{\"a\": 1}\n\nfunc Reg(s string) int { all[s] = 1; return len(all) }\n\nvar all = map[string]int{}\n\nfunc Len(l []string) int { return len(l) }\n"
	libObject := compilePkg(t, dir, "lib", "example.com/lib", lib).File
	cfg, err := os.ReadFile(importcfg(t))
	if err != nil {
		t.Fatal(err)
	}
	withLib := filepath.Join(dir, "importcfg")
	write(t, withLib, string(cfg)+"\npackagefile example.com/lib="+libObject+"\n")
	const decls = `package main

import "example.com/lib"

type T struct{ n int }

func (t T) String() string { return names[t.n] }

type stringer interface{ String() string }

func text(s stringer) string { return s.String() }

type V struct{}

func (V) String() string { return string(rune(ONE)) }

func one() int { return ONE }

func viaOne() int { return one() }

func call(f func() int) int { return f() }

func counter() func() int { n := 0; return func() int { n++; return n } }

type S struct{ n int }

func (s S) get() int { return s.n }

func handler() { count++; mode = "b"; hold(copied); held = &pointed; lib.Set = 1 }

func hold(l []int) { keep = l }

func main() { handler(); println(iface, next(), static(), viaOne(), limit, lib.Table) }

var (
	names   = []string{"a"}
	version = "v1"
	mode    = "a"
	state   = S{1}
	count   int
	copied  = []int{1}
	filled  = map[string]int{"a": 1}
	pointed = 1
	held    *int
	keep    []int
	limit   = LIMIT
	number  = 5
	iface   stringer = T{0}
	made    = make(stringers, 1)
	next    = counter()
	static  = func() int { return 1 }
)

type stringers []stringer
`
	for _, tc := range []struct{ name, after, want string }{
		{"unchanged function", "var a = call(viaTwo)\n\nfunc viaTwo() int { return number }\n", ""},
		{"counter", "var a = count + 1\n", "main.count, which the program may change"},
		{"through functions", "var a = f()\n\nfunc f() int { return func() int { return count }() }\n", "main.count, which the program may change"},
		{"pointer", "var a = pointed + call(static)\n", "main.pointed, which the program may change"},
		{"part of a string", "var a = one2(version[1:])\n\nfunc one2(s string) int { return len(s) }\n", ""},
		{"string that changes", "var a = one2(mode)\n\nfunc one2(s string) int { return len(s) }\n", "main.mode, which the program may change"},
		{"method", "var a = state.get()\n", "main.state, which the program may change"},
		{"table", "var a = len(names[0])\n", "reads main.names"},
		{"copied", "var a = f(copied)\n\nfunc f(l []int) int { return l[0] }\n", "reads main.copied"},
		{"computed", "var a = f(filled)\n\nfunc f(m map[string]int) int { return m[\"a\"] }\n", "main.filled, which the program may change"},
		{"new function calls a changed one", "var a = one()\n", ""},
		{"old function calls a changed one", "var a = viaOne()\n", "main.one, which changed in the same save"},
		{"value of a changed function", "var a = call(one)\n", "main.one, which changed in the same save"},
		{"changed value", "var a = number + limit\n", ""},
		{"changed value, through a function", "var a = f()\n\nfunc f() int { return limit }\n", "main.limit, whose initial value changed in the same save"},
		{"table of functions", "var a = map[string]func() int{\"one\": one, \"via\": viaOne, \"count\": func() int { return count }}\n", ""},
		{"table of functions, and a call", "var a = []int{[]func() int{viaOne}[0]()}\n", "main.one, which changed in the same save"},
		{"method of an interface", "var a = text(T{0})\n", "reads main.names"},
		{"function with a state", "var a = next()\n", "main.next, which the program may change"},
		{"function without a state", "var a = static()\n", ""},
		{"later", "var a = text(U{})\n\nvar b = viaTwo()\n\nfunc viaTwo() int { return number + len(a) }\n\ntype U struct{}\n\nfunc (U) String() string { return \"\" }\n", ""},
		{"later, not seen by the compiler", "var a = f(U{})\n\nfunc f(s any) string { return s.(stringer).String() }\n\nvar b = viaOther()\n\nfunc viaOther() int { return number }\n\ntype U struct{}\n\nfunc (U) String() string { return string(rune(b)) }\n", "main.b, which gets its initial value later"},
		{"new variables", "var a = f()\n\nfunc f() int { calls++; return calls }\n\nvar calls = 10\n", ""},
		{"another package's table", "var a = lib.Len(lib.Table)\n", "reads example.com/lib.Table"},
		{"another package's state", "var a = lib.Reg(\"x\")\n", "example.com/lib.all, which the program may change"},
		{"another package's variable", "var a = lib.Set\n", "example.com/lib.Set, which the program may change"},
		{"type that has a changed method", "var a = f(V{})\n\nfunc f(s any) string { return s.(stringer).String() }\n", "main.V.String, which changed in the same save"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := strings.NewReplacer("ONE", "1", "LIMIT", "10").Replace(decls)
			after := strings.NewReplacer("ONE", "11", "LIMIT", "20").Replace(decls) + "\n" + tc.after
			got := checkInits(t, map[string]string{"example.com/lib": libObject}, withLib, []string{before, lib}, []string{after, lib}, nil)
			if got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}

	// The other package changes too.
	t.Run("with another package", func(t *testing.T) {
		const lib = "package lib\n\ntype I interface{ Get() int }\n\ntype T struct{}\n\nfunc (T) Get() int { return ONE }\n\nvar Made = mk()\n\nfunc mk() I { return T{} }\n\nvar Table = []string{LIMIT}\n\nfunc One() int { return ONE }\n\nfunc Via() int { return One() }\n\nfunc Free() int { return len(other) }\n\nvar other = []int{1}\n"
		const main = "package main\n\nimport \"example.com/lib\"\n\nfunc main() { println(lib.Free()) }\n"
		oldLib := strings.NewReplacer("ONE", "1", "LIMIT", "`a`").Replace(lib)
		newLib := strings.NewReplacer("ONE", "11", "LIMIT", "`b`").Replace(lib) + "\nvar Next = mk()\n\nfunc Fresh() int { return 5 }\n"
		dir := t.TempDir()
		o, n := compilePkg(t, dir, "old", "example.com/lib", oldLib), compilePkg(t, dir, "new", "example.com/lib", newLib)
		d, err := Objects(o, n, "example.com/lib")
		if err != nil {
			t.Fatal(err)
		}
		withLib := filepath.Join(dir, "importcfg")
		write(t, withLib, string(cfg)+"\npackagefile example.com/lib="+n.File+"\n")
		libs := map[string]string{"example.com/lib": n.File}
		for _, tc := range []struct {
			after, want string
			added       bool // lib is new to the program
		}{
			{"var a = lib.One()\n", "", false},
			{"var a = lib.Fresh()\n", "", false},
			{"var a = lib.Free()\n", "", false},
			{"var a = lib.Via()\n", "example.com/lib.One, which changed in the same save", false},
			{"var a = lib.Via()\n", "", true},
			{"var a = lib.Table[0]\n", "example.com/lib.Table, whose initial value changed in the same save", false},
			{"var a = lib.Table[0]\n", "", true},
			{"var a = get(lib.Made)\n\nfunc get(i lib.I) int { return i.Get() }\n", "example.com/lib.Made, which has functions that may have changed in the same save", false},
			{"var a = lib.Next.Get()\n", "", false},
		} {
			saved := map[string]*Result{"example.com/lib": d}
			if tc.added {
				saved["example.com/lib"] = nil
			}
			if got := checkInits(t, libs, withLib, []string{main, oldLib}, []string{main + "\n" + tc.after, newLib}, saved); got != tc.want {
				t.Errorf("%q, new package: %v: got %q, want %q", tc.after, tc.added, got, tc.want)
			}
		}
	})

	// The same package, but with cgo.
	before := strings.NewReplacer("ONE", "1", "LIMIT", "10").Replace(decls)
	after := before + "\nvar a = lib.Len(nil)\n"
	if got, want := checkInits(t, nil, withLib, []string{before, lib}, []string{after, lib}, nil), "example.com/lib.Len, which is in a package that uses cgo"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// What the standard library knows is another matter, but for what the program is
// seen to set, and flags.
func TestCheckInitsSettings(t *testing.T) {
	for _, tc := range []struct{ name, set, value, want string }{
		{"environment", "", `os.Getenv("A")`, ""},
		{"environment that changes", `os.Setenv("A", "1")`, `os.Getenv("A")`, "os.Getenv, but the program sets environment variables"},
		{"in a function", "defer os.Clearenv()", "env()", "os.LookupEnv, but the program sets environment variables"},
		{"test of the environment", `(&testing.T{}).Setenv("A", "1")`, "env()", "os.LookupEnv, but the program sets environment variables"},
		{"nothing of it", `os.Setenv("A", "1")`, "len(os.Args)", ""},
		{"short tests", "", "testing.Short()", "testing.Short, but flags are parsed at startup"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := "package main\n\nimport (\n\t\"os\"\n\t\"testing\"\n)\n\nvar _ testing.T\n\nfunc env() bool { _, ok := os.LookupEnv(\"A\"); return ok }\n\nfunc main() { println(env()); " + tc.set + " }\n"
			if got := checkInits(t, nil, importcfg(t), []string{before}, []string{before + "\nvar a = " + tc.value + "\n"}, nil); got != tc.want {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// checkInits returns what CheckInits finds for a change of package main. libs
// are the objects of what it imports, nil if that uses cgo, and before and
// after the sources of all packages. saved is what changed in the others.
func checkInits(t *testing.T, libs map[string]string, importcfg string, before, after []string, saved map[string]*Result) string {
	t.Helper()
	dir := t.TempDir()
	d, err := Objects(compileWith(t, dir, "a", "main", before[0], importcfg), compileWith(t, dir, "b", "main", after[0], importcfg), "main")
	if err != nil {
		t.Fatal(err)
	}
	if !d.OnlyInit {
		t.Fatalf("other changes: %v", d.Warnings)
	}
	c := withInits(t, dir, "d", after[0], importcfg)
	in, err := NewInits(withInits(t, dir, "c", before[0], importcfg), c, "main", d)
	if err != nil {
		t.Fatal(err)
	}
	var files []string
	for i, src := range slices.Concat(before, after) {
		files = append(files, filepath.Join(dir, fmt.Sprintf("src%d.go", i)))
		write(t, files[i], src)
	}
	uses, err := PointersIn(files)
	if err != nil {
		t.Fatal(err)
	}
	var without []string
	if libs == nil {
		without = []string{"example.com/lib"}
	}
	all := map[string]*Result{"main": d}
	maps.Copy(all, saved)
	err = CheckInits(libs, without, "main", c, in.Run, all, uses, nil)
	var use *InitUse
	if errors.As(err, &use) {
		return use.Name + ", " + use.Why
	}
	if err != nil {
		t.Fatal(err)
	}
	var reads []string
	for _, in := range in.Run {
		for _, v := range in.Reads {
			reads = append(reads, "reads "+v.Name)
		}
	}
	return strings.Join(reads, ", ")
}

func write(t *testing.T, file, data string) {
	t.Helper()
	if err := os.WriteFile(file, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}
