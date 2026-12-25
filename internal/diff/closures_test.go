package diff

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// What happens to the closures the old code created: which are patched, which
// only get another name, and which must keep their old code.
func TestClosures(t *testing.T) {
	const decls = `package main

import "fmt"

type T struct {
	n int
	s string
}

func (t *T) Set() { t.n++ }

var hs []func() string

func each(yield func(int) bool) { yield(1) }

func main() { fmt.Println(len(hs), T{}, each) }

`
	for _, tc := range []struct {
		name, before, after string
		changed             []string
		closures            map[string]string
		kept                bool
	}{
		{"body only",
			`func F(a, b string) { hs = append(hs, func() string { return a + b }) }`,
			`func F(a, b string) { hs = append(hs, func() string { return a + "-" + b }) }`,
			[]string{"main.F", "main.F.func1"}, nil, false},
		{"only what it defers",
			`func F(p, q func(string)) { hs = append(hs, func() string { defer println("a", len(hs)); return "" }) }`,
			`func F(p, q func(string)) { hs = append(hs, func() string { defer println("b", len(hs)); return "" }) }`,
			[]string{"main.F", "main.F.func1"}, nil, false},
		{"captures swapped, same types",
			`func F(a, b string) { hs = append(hs, func() string { return "a" + a + "b" + b }) }`,
			`func F(a, b string) { hs = append(hs, func() string { return "b" + b + "a" + a }) }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, true},
		{"another variable of the same type",
			`func F(user, password string) { println(user, password); hs = append(hs, func() string { return "x" + user }) }`,
			`func F(user, password string) { println(user, password); hs = append(hs, func() string { return "x" + password }) }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, true},
		{"one more capture",
			`func F(a string, t *T) { println(t); hs = append(hs, func() string { return a }) }`,
			`func F(a string, t *T) { println(t); hs = append(hs, func() string { return a + t.s }) }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, true},
		{"now captured by reference",
			`func F(n int) { hs = append(hs, func() string { return fmt.Sprint(n) }) }`,
			`func F(n int) { hs = append(hs, func() string { return fmt.Sprint(n, 1) }); n++ }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, true},
		{"pointer to another type",
			`func F() { p := new(int); hs = append(hs, func() string { return fmt.Sprint(p) }) }`,
			`func F() { p := new(T); hs = append(hs, func() string { return fmt.Sprint(p, 1) }) }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, true},
		{"same name, inner variable",
			`func F(a string) { { b := a + "x"; println(b) }; hs = append(hs, func() string { return a }) }`,
			`func F(a string) { { a := a + "x"; hs = append(hs, func() string { return a + "!" }) } }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, true},
		{"inserted before others",
			`func F() {
	hs = append(hs, func() string { return "A" })
	hs = append(hs, func() string { return "B" })
}`,
			`func F() {
	hs = append(hs, func() string { return "new" })
	hs = append(hs, func() string { return "A" })
	hs = append(hs, func() string { return "B" })
}`,
			[]string{"main.F"}, map[string]string{"main.F.func1": "main.F.func2", "main.F.func2": "main.F.func3"}, false},
		{"inserted between, and the last one edited",
			`func F() {
	hs = append(hs, func() string { return "A" })
	hs = append(hs, func() string { return "B" })
}`,
			`func F() {
	hs = append(hs, func() string { return "A" })
	hs = append(hs, func() string { return "new" })
	hs = append(hs, func() string { return "B2" })
}`,
			[]string{"main.F"}, map[string]string{"main.F.func2": ""}, true},
		{"removed",
			`func F() {
	hs = append(hs, func() string { return "A" })
	hs = append(hs, func() string { return "B" })
}`,
			`func F() {
	hs = append(hs, func() string { return "B" })
}`,
			[]string{"main.F"}, map[string]string{"main.F.func1": "", "main.F.func2": "main.F.func1"}, true},
		{"nested",
			`func F(a string) { hs = append(hs, func() string { g := func() string { return a }; hs = append(hs, g); return g() }) }`,
			`func F(a string) { hs = append(hs, func() string { g := func() string { return a + "!" }; hs = append(hs, g); return g() }) }`,
			[]string{"main.F", "main.F.func1", "main.F.func1.1"}, nil, false},
		{"called on the spot, same captures",
			`func F(a string) { for { func() { println(a) }() } }`,
			`func F(a string) { for { func() { println(a, 1) }() } }`,
			[]string{"main.F", "main.F.func1"}, nil, false},
		{"called on the spot, one more capture",
			`func F(a, b string) { println(b); for { func() { println(a) }() } }`,
			`func F(a, b string) { println(b); for { func() { println(a, b) }() } }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, true},
		{"another signature",
			`func F() { f := func(a int) int { return a }; for { println(f(1)) } }`,
			`func F() { f := func(a, b int) int { return a + b }; for { println(f(1, 2)) } }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, true},
		{"parameters renamed",
			`func F() { f := func(a int) int { return a }; for { println(f(1)) } }`,
			`func F() { f := func(b int) int { return b + 1 }; for { println(f(1)) } }`,
			[]string{"main.F", "main.F.func1"}, nil, false},
		{"on the stack: gone when its call returns",
			`func F(a, b string) { f := func() string { return "a" + a + b }; println(f(), f()) }`,
			`func F(a, b string) { f := func() string { return "b" + b + a }; println(f(), f()) }`,
			[]string{"main.F"}, map[string]string{"main.F.func1": ""}, false},
		{"go and defer wrappers are left alone",
			`func F(a, b string) { go println(a, b); defer println(a) }`,
			`func F(a, b string) { go println(b, a, 1); defer println(b) }`,
			[]string{"main.F"}, nil, false},
		{"range over func, other variable",
			`func F(a, b int) int { for v := range each { a += v }; return a + b }`,
			`func F(a, b int) int { for v := range each { b += v }; return a + b }`,
			[]string{"main.F"}, map[string]string{"main.F-range1": ""}, false},
		{"function removed",
			`func F(a string) { hs = append(hs, func() string { return a }) }`,
			``,
			nil, map[string]string{"main.F.func1": ""}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := objects(t, "main", decls+tc.before+"\n", decls+tc.after+"\n")
			if len(r.Warnings) > 0 {
				t.Fatalf("warnings = %q", r.Warnings)
			}
			if !slices.Equal(r.Changed, tc.changed) {
				t.Errorf("changed = %v, want %v", r.Changed, tc.changed)
			}
			if !maps.Equal(r.Closures, tc.closures) {
				t.Errorf("closures = %v, want %v", r.Closures, tc.closures)
			}
			if got := slices.Equal(r.Kept, []string{"main.F"}); got != tc.kept {
				t.Errorf("kept = %v, want main.F there: %v", r.Kept, tc.kept)
			}
		})
	}
}

// A function that makes a closure counts as changed if only the closure did.
func TestInside(t *testing.T) {
	const f, f1, f11, f2 = "main.F", "main.F.func1", "main.F.func1.1", "main.F.func2"
	const two = "func F() { hs = append(hs, func() { println(%s) }, func() { println(%s) }) }"
	const nested = "func F(a string) { println(%q); hs = append(hs, func() { println(%q); hs = append(hs, func() { println(a, %q) }) }) }"
	const deferred = "func F() { hs = append(hs, func() { defer println(%s, len(hs)) }) }"
	for _, tc := range []struct {
		name, before, after string
		want                map[string][]string
	}{
		{"one of two", fmt.Sprintf(two, "1", "2"), fmt.Sprintf(two, "1", "3"), map[string][]string{f: {f2}}},
		{"both", fmt.Sprintf(two, "1", "2"), fmt.Sprintf(two, "3", "4"), map[string][]string{f: {f1, f2}}},
		{"swapped", fmt.Sprintf(two, "1", "2"), fmt.Sprintf(two, "2", "1"), nil},
		{"the innermost", fmt.Sprintf(nested, "a", "b", "c"), fmt.Sprintf(nested, "a", "b", "d"), map[string][]string{f: {f1, f11}, f1: {f11}}},
		{"the outer one", fmt.Sprintf(nested, "a", "b", "c"), fmt.Sprintf(nested, "a", "d", "c"), map[string][]string{f: {f1}}},
		{"both of them", fmt.Sprintf(nested, "a", "b", "c"), fmt.Sprintf(nested, "a", "d", "d"), map[string][]string{f: {f1, f11}}},
		{"the function too", fmt.Sprintf(nested, "a", "b", "c"), fmt.Sprintf(nested, "d", "b", "d"), map[string][]string{f1: {f11}}},
		{"what it defers", fmt.Sprintf(deferred, "1"), fmt.Sprintf(deferred, "2"), map[string][]string{f: {f1}}},
		{"no closure", "func F() { println(1) }", "func F() { println(2) }", nil},
		{"another capture", "func F(a, b int) { hs = append(hs, func() { println(a) }) }", "func F(a, b int) { hs = append(hs, func() { println(b) }) }", nil},
	} {
		const decls = "package main\n\nvar hs []func()\n\nfunc main() {}\n\n"
		r := objects(t, "main", decls+tc.before+"\n", decls+tc.after+"\n")
		for _, in := range r.Inside {
			slices.Sort(in)
		}
		if !maps.EqualFunc(r.Inside, tc.want, slices.Equal) || !slices.Contains(r.Changed, f) {
			t.Errorf("%s: %v, want %v; changed: %q, closures: %v", tc.name, r.Inside, tc.want, r.Changed, r.Closures)
		}
	}
}

// A captured variable can get another type although its declaration reads the
// same. The type of what the closure's function allocates for it shows that.
func TestClosureCaptureType(t *testing.T) {
	src := "package main\n\nconst K = %s\n\nvar h func()\n\nfunc pick[T any](v T) T { return v }\n\nfunc F() { v := pick(K); h = func() { println(v) } }\n\nfunc main() { F(); h() }\n"
	r := objects(t, "main", strings.Replace(src, "%s", "1", 1), strings.Replace(src, "%s", `"abc"`, 1))
	if want := map[string]string{"main.F.func1": ""}; !maps.Equal(r.Closures, want) || !slices.Equal(r.Kept, []string{"main.F"}) {
		t.Errorf("closures = %v, kept = %v: a closure that has an int must not run code for a string", r.Closures, r.Kept)
	}
}

// Without knowing what the old closures capture, none is taken for the same.
func TestClosuresUnknown(t *testing.T) {
	src := "package main\n\nvar h func() string\n\nfunc F(a string) { h = func() string { return a + %q } }\n\nfunc main() { F(\"\") }\n"
	dir := t.TempDir()
	a, b := compile(t, dir, "a", sprintf(src, "1")), compile(t, dir, "b", sprintf(src, "2"))
	a.Captures = nil
	r, err := Objects(a, b, "main")
	if err != nil {
		t.Fatal(err)
	}
	if want := map[string]string{"main.F.func1": ""}; !maps.Equal(r.Closures, want) || !slices.Equal(r.Kept, []string{"main.F"}) {
		t.Errorf("closures = %v, kept = %v", r.Closures, r.Kept)
	}
}

// Generated files point to their source with //line: positions name a file
// that is not Go, or not there. Nothing may be assumed about those closures.
func TestClosuresLineDirective(t *testing.T) {
	src := "package main\n\nvar h func() string\n\n//line page.templ:7\nfunc F(a, b string) { h = func() string { return %s } }\n\nfunc main() { F(\"\", \"\") }\n"
	r := objects(t, "main", strings.Replace(src, "%s", `"a" + a + b`, 1), strings.Replace(src, "%s", `"b" + b + a`, 1))
	if want := map[string]string{"main.F.func1": ""}; !maps.Equal(r.Closures, want) || !slices.Equal(r.Changed, []string{"main.F"}) {
		t.Errorf("changed = %v, closures = %v", r.Changed, r.Closures)
	}
}

const generic = `package main

import "fmt"

func Show[T any](x T) string { return %s }

func main() { fmt.Println(Show(1), Show("s")) }
`

func TestGenericBody(t *testing.T) {
	r := objects(t, "main", strings.Replace(generic, "%s", `"a"`, 1), strings.Replace(generic, "%s", `"b"`, 1))
	want := []string{"main.Show[go.shape.int]", "main.Show[go.shape.string]"}
	if len(r.Warnings) > 0 || !slices.Equal(r.Changed, want) {
		t.Errorf("changed = %v, warnings = %q; want %v and none", r.Changed, r.Warnings, want)
	}
}

// The body's needs from its type parameters are in a dictionary that callers
// pass; those running now pass the old one.
func TestGenericDictionary(t *testing.T) {
	r := objects(t, "main", strings.Replace(generic, "%s", `"a"`, 1), strings.Replace(generic, "%s", `fmt.Sprint([]T{x})`, 1))
	if !hasWarning(r, "uses its type parameters differently") {
		t.Errorf("warnings = %q", r.Warnings)
	}
}

// The compiler moves the initialization of a large map out of init.
func TestLargeMap(t *testing.T) {
	src := func(v string) string {
		var sb strings.Builder
		sb.WriteString("package main\n\nvar m = map[string]string{\n")
		for i := range 60 {
			sb.WriteString("\t\"k" + strings.Repeat("x", i) + "\": \"" + v + "\",\n")
		}
		sb.WriteString("}\n\nfunc main() { println(m[\"k\"]) }\n")
		return sb.String()
	}
	if r := objects(t, "main", src("a"), src("b")); !hasWarning(r, "initialization changed") && !hasWarning(r, "initial value changed") {
		t.Errorf("changed = %v, warnings = %q; want a restart", r.Changed, r.Warnings)
	}
}

// The dictionaries of generic functions that call each other refer to each
// other: comparing them must not follow every path.
func TestRecursiveGenerics(t *testing.T) {
	const n = 12
	prog := func(first string) string {
		var sb strings.Builder
		sb.WriteString("package main\n\nfunc main() { f0(3, 1.5); f0(3, \"x\") }\n")
		for i := range n {
			fmt.Fprintf(&sb, "\nfunc f%d[T any](n int, x T) {\n\tif n == 0 {\n\t\treturn\n\t}\n", i)
			if i == 0 {
				fmt.Fprintf(&sb, "\tprintln(%q)\n", first)
			}
			for j := range n {
				fmt.Fprintf(&sb, "\tf%d(n-1, []T{x}[0])\n", j)
			}
			sb.WriteString("}\n")
		}
		return sb.String()
	}
	t0 := time.Now()
	res := objects(t, "main", prog("a"), prog("b"))
	if d := time.Since(t0); d > 20*time.Second {
		t.Errorf("took %v", d)
	}
	if len(res.Warnings) > 0 || !slices.Equal(res.Changed, []string{"main.f0[go.shape.float64]", "main.f0[go.shape.string]"}) {
		t.Errorf("changed %q, warnings %q", res.Changed, res.Warnings)
	}
}
