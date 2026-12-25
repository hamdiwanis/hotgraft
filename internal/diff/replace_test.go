package diff

import (
	"fmt"
	"go/build"
	"maps"
	"path/filepath"
	"slices"
	"testing"
)

// program follows a program of one package, main, from save to save.
type program struct {
	t    *testing.T
	dir  string
	n    int
	now  Object
	sigs map[string]string
	past Past
}

// verdict is what becomes of a save.
type verdict struct {
	replaced *Replaced
	res      *Result
	refused  []string
}

func (p *program) compile(src string) (Object, map[string]string) {
	p.t.Helper()
	p.n++
	name := fmt.Sprint("v", p.n)
	o := compile(p.t, p.dir, name, src)
	sigs, err := Signatures([]string{filepath.Join(p.dir, name+".go")})
	if err != nil {
		p.t.Fatal(err)
	}
	return o, sigs
}

func newProgram(t *testing.T, src string) *program {
	t.Helper()
	p := &program{t: t, dir: t.TempDir()}
	p.now, p.sigs = p.compile(src)
	return p
}

// save compares src with the code before it, which it replaces.
func (p *program) save(src string) verdict {
	p.t.Helper()
	o, sigs := p.compile(src)
	r, err := Replace([]Package{{Path: "main", Old: p.now.File, New: o.File, OldSigs: p.sigs, NewSigs: sigs, Gone: p.now.Gone}}, &p.past)
	if err != nil {
		p.t.Fatal(err)
	}
	next := o
	next.Replaced = r
	d, err := Objects(p.now, next, "main")
	if err != nil {
		p.t.Fatal(err)
	}
	v := verdict{replaced: r, res: d}
	for _, f := range slices.Concat(r.Refused, d.Refused) {
		by := make([]any, len(f.By))
		for i, s := range f.By {
			by[i] = s
		}
		v.refused = append(v.refused, f.Func+" "+fmt.Sprintf(f.Why, by...))
	}
	p.past.Add(r, d)
	o.Gone = d.Gone
	p.now = o
	maps.Copy(p.sigs, sigs)
	return v
}

// leave returns what no goroutine may be in.
func (v verdict) leave() []string {
	all := maps.Clone(v.res.Leave)
	maps.Copy(all, v.replaced.Leave)
	return slices.Sorted(maps.Keys(all))
}

const replaceDecls = `package main

type T struct{ n int }

type I interface{ M(int) int }

var hs []func(string)

var sink any

func main() { H("x") }

`

func TestReplace(t *testing.T) {
	const f1, f2 = "func F(a string) int { println(a); return 1 }\n", "func F(a string, n int) int { println(a, n); return n }\n"
	both := func(s string) [2]string { return [2]string{f1 + fmt.Sprintf(s, `"a"`), f2 + fmt.Sprintf(s, `"a", 2`)} }
	// Before Go 1.27, what a loop over a function defers was named after the
	// function around it, and is the same code for all bodies in between.
	loop, loops := "main.H-range1.deferwrap1", []string{"main.H", "main.H-range1-range1", "main.H-range1-range1.deferwrap1"}
	bodies := []string{"main.H", "main.H-range1", "main.H-range1-range1"}
	if !slices.Contains(build.Default.ReleaseTags, "go1.27") {
		loop, loops, bodies = "main.H.deferwrap1", []string{"main.H", "main.H.deferwrap1"}, []string{"main.H"}
	}
	promoted := "main.(*O).F" // T's, where O embeds T
	if slices.Contains(build.Default.ReleaseTags, "go1.28") {
		promoted = "main..embed.1.0.main.(*T).F" // one for all types like O
	}
	for _, tc := range []struct {
		name    string
		src     [2]string // F(a) before and F(a, n) after, or others
		funcs   []string  // what is replaced, if not main.F
		changed []string  // the callers
		leave   []string
		refused []string
	}{
		{name: "one caller", src: both("func H(s string) { F(%s) }"),
			changed: []string{"main.H"}, leave: []string{"main.H"}},
		{name: "a caller of a caller is not affected", src: both("func H(s string) { G() }\nfunc G() { F(%s) }"),
			changed: []string{"main.G"}, leave: []string{"main.G"}},
		{name: "no caller", src: both("func H(s string) { if false { F(%s) } }")},
		{name: "recursive", src: [2]string{
			"func F(a string) { if a != \"\" { F(a[1:]) } }\nfunc H(s string) { F(s) }",
			"func F(a string, n int) { if a != \"\" { F(a[1:], n+1) } }\nfunc H(s string) { F(s, 0) }"},
			changed: []string{"main.H"}, leave: []string{"main.F", "main.H"}},
		{name: "with a call that recovers", src: [2]string{
			"func F(a string) { defer func() { println(recover() != nil) }(); panic(a) }\nfunc H(s string) { F(s) }",
			"func F(a string, n int) { defer func() { println(recover() != nil, 2) }(); panic(a) }\nfunc H(s string) { F(s, 0) }"},
			changed: []string{"main.F.func1", "main.H"}, leave: []string{"main.H"}},
		{name: "go and defer", src: both("func H(s string) { go F(%s); defer F(%[1]s) }"),
			changed: []string{"main.H"}, leave: []string{"main.H", "main.H.deferwrap2", "main.H.gowrap1"}},
		{name: "in a closure that is kept", src: both("func H(s string) { hs = append(hs, func(x string) { F(%s) }) }"),
			changed: []string{"main.H", "main.H.func1"}, leave: []string{"main.H.func1"}},
		{name: "in a deferred call of a closure", src: both("func H(s string) { hs = append(hs, func(x string) { defer F(%s) }) }"),
			changed: []string{"main.H", "main.H.func1"}, leave: []string{"main.H.func1", "main.H.func1.deferwrap1"}},
		{name: "in a closure on the stack", src: [2]string{
			f1 + "func H(s string) { f := func() { F(s) }; f(); f() }",
			f2 + "func H(s string) { f := func() { F(s, 1) }; f(); f() }"},
			changed: []string{"main.H", "main.H.func1"}, leave: []string{"main.H.func1"}},
		{name: "in a closure on the stack that captures something else", src: [2]string{
			f1 + "func H(s string) { n := len(s); println(n); f := func() { F(s) }; f(); f() }",
			f2 + "func H(s string) { n := len(s); println(n); f := func() { F(s, n) }; f(); f() }"},
			changed: []string{"main.H"}, leave: []string{"main.H"}},
		{name: "in a loop over a function", src: both("func seq(yield func() bool) { for yield() {} }\nfunc H(s string) { for range seq { F(%s); defer F(%[1]s) } }"),
			changed: []string{"main.H", "main.H-range1"}, leave: []string{"main.H", "main.H-range1", loop}},
		{name: "in a loop in a loop over a function", src: both("func seq(yield func() bool) { for yield() {} }\nfunc H(s string) { for range seq { for range seq { defer F(%s) } } }"),
			changed: bodies, leave: loops},
		{name: "in a loop over a function that captures something else", src: [2]string{
			f1 + "func seq(yield func() bool) { for yield() {} }\nfunc H(s string) { n := len(s); println(n); for range seq { F(s) } }",
			f2 + "func seq(yield func() bool) { for yield() {} }\nfunc H(s string) { n := len(s); println(n); for range seq { F(s, n) } }"},
			changed: []string{"main.H"}, leave: []string{"main.H"}},
		{name: "in a closure that captures something else", src: [2]string{
			f1 + "func H(s string) { n := len(s); hs = append(hs, func(string) { F(s) }); println(n) }",
			f2 + "func H(s string) { n := len(s); hs = append(hs, func(string) { F(s, n) }); println(n) }"},
			refused: []string{"main.F called by closures that main.H made before"}},
		{name: "a closure of init", src: both("func H(s string) {}\nfunc init() { hs = append(hs, func(x string) { F(%s) }) }"),
			changed: []string{"main.init.0", "main.init.0.func1"}, leave: []string{"main.init.0.func1"}},
		{name: "in init", src: both("func H(s string) {}\nfunc init() { F(%s) }"),
			refused: []string{"main.F called by main.init.0, which only runs at startup"}},
		{name: "for a variable", src: both("func H(s string) {}\nvar v = F(%s)"),
			refused: []string{"main.F called by main.init, which only runs at startup"}},
		{name: "in main", src: [2]string{f1 + "func H(s string) {}\n", f2 + "func H(s string) {}\n"}},
		{name: "a function value", src: [2]string{
			f1 + "func H(s string) { f := F; sink = f; F(s) }",
			f2 + "func H(s string) { f := F; sink = f; F(s, 1) }"},
			changed: []string{"main.H"}, leave: []string{"main.H"}, refused: []string{"main.F which main.H uses as a value"}},
		{name: "a function value that is gone", src: [2]string{
			f1 + "func H(s string) { f := F; sink = f }",
			f2 + "func H(s string) { F(s, 1) }"},
			refused: []string{"main.F which main.H uses as a value"}},
		{name: "in a table", src: [2]string{
			f1 + "var table = map[string]any{\"a\": F}\nvar arr = [1]any{F}\nfunc H(s string) {}",
			f2 + "var table = map[string]any{\"a\": F}\nvar arr = [1]any{F}\nfunc H(s string) {}"},
			refused: []string{"main.F which main.arr uses as a value", "main.F which main.init uses as a value"}},
		{name: "go without arguments", src: [2]string{
			"func F() {}\nfunc H(s string) { go F() }", "func F() int { return 1 }\nfunc H(s string) { go F() }"},
			refused: []string{"main.F which main.H uses as a value"}},
		{name: "a generic function", src: [2]string{
			"func F[X any](x X) {}\nfunc H(s string) { F(1) }", "func F[X any](x X, n int) {}\nfunc H(s string) { F(1, 2) }"},
			funcs: []string{}, refused: []string{"main.F which is generic"}},
		{name: "called by a generic function", src: both("func G[X any](x X) { F(%s) }\nfunc H(s string) { G(1) }"),
			changed: []string{"main.G[go.shape.int]"}, leave: []string{"main.G[go.shape.int]"}},
		{name: "a caller that is gone", src: [2]string{
			f1 + "func H(s string) { G() }\nfunc G() { F(\"a\") }", f2 + "func H(s string) { F(s, 1) }"},
			funcs: []string{"main.F", "main.G"}, changed: []string{"main.H"}, leave: []string{"main.G", "main.H"}},
		{name: "a caller that is gone and was a value", src: [2]string{
			f1 + "func H(s string) { sink = G }\nfunc G() { F(\"a\") }", f2 + "func H(s string) { F(s, 1) }"},
			funcs: []string{"main.F", "main.G"}, refused: []string{"main.F called by main.G, which main.H uses as a value"}},
		{name: "caller and callee", src: [2]string{
			f1 + "func G(a string) { F(a) }\nfunc H(s string) { G(s) }", f2 + "func G(a string, n int) { F(a, n) }\nfunc H(s string) { G(s, 1) }"},
			funcs: []string{"main.F", "main.G"}, changed: []string{"main.H"}, leave: []string{"main.G", "main.H"}},
		{name: "a method", src: [2]string{
			"func (t *T) F(a string) {}\nfunc H(s string) { sink = new(T); new(T).F(s) }",
			"func (t *T) F(a string, n int) {}\nfunc H(s string) { sink = new(T); new(T).F(s, 1) }"},
			funcs: []string{"main.(*T).F"}, changed: []string{"main.H"}, leave: []string{"main.H"}},
		{name: "a method with a value receiver", src: [2]string{
			"func (t T) F(a string) {}\nfunc H(s string) { T{}.F(s) }", "func (t T) F(a string, n int) {}\nfunc H(s string) { T{}.F(s, 1) }"},
			funcs: []string{"main.(*T).F", "main.T.F"}, changed: []string{"main.H"}, leave: []string{"main.(*T).F", "main.H"}},
		{name: "a method with a value receiver as a value", src: [2]string{
			"func (t T) F(a string) {}\nfunc H(s string) { sink = (*T).F }", "func (t T) F(a string, n int) {}\nfunc H(s string) { sink = (*T).F }"},
			funcs: []string{"main.(*T).F", "main.T.F"}, refused: []string{"main.T.F called by main.(*T).F, which main.H uses as a value"}},
		{name: "another receiver", src: [2]string{
			"func (t T) F(a string) {}\nfunc H(s string) { T{}.F(s) }", "func (t *T) F(a string) {}\nfunc H(s string) { new(T).F(s) }"},
			funcs: []string{}, refused: []string{"main.(*T).F whose receiver was a pointer or became one"}},
		{name: "a method value", src: [2]string{
			"func (t *T) F(a string) {}\nfunc H(s string) { hs = append(hs, new(T).F) }",
			"func (t *T) F(a string, n int) {}\nfunc H(s string) { new(T).F(s, 1) }"},
			funcs: []string{"main.(*T).F", "main.(*T).F-fm"}, refused: []string{"main.(*T).F which main.H uses as a value"}},
		{name: "a method expression", src: [2]string{
			"func (t *T) F(a string) {}\nfunc H(s string) { sink = (*T).F }",
			"func (t *T) F(a string, n int) {}\nfunc H(s string) { sink = (*T).F }"},
			funcs: []string{"main.(*T).F"}, refused: []string{"main.(*T).F which main.H uses as a value"}},
		{name: "a method of an interface", src: [2]string{
			"func (t *T) M(a int) int { return a }\nfunc H(s string) { var i I = new(T); println(i.M(1)) }",
			"func (t *T) M(a int, b string) int { return a }\nfunc H(s string) { println(new(T).M(1, s)) }"},
			funcs: []string{"main.(*T).M"}, refused: []string{"main.(*T).M which the interface main.I has"}},
		{name: "a promoted method", src: [2]string{
			"type O struct { *T }\nfunc (t *T) F(a string) {}\nfunc H(s string) { sink = new(O); O{}.F(s) }",
			"type O struct { *T }\nfunc (t *T) F(a string, n int) {}\nfunc H(s string) { sink = new(O); O{}.F(s, 1) }"},
			funcs: []string{"main.(*O).F", "main.(*T).F", "main.O.F"}, changed: []string{"main.H"}, leave: []string{"main.(*O).F", "main.H", "main.O.F"}},
		{name: "a promoted method of a pointer type", src: [2]string{
			"type O struct { T }\nfunc (t *T) F(a string) {}\nfunc H(s string) { sink = new(O); new(O).F(s) }",
			"type O struct { T }\nfunc (t *T) F(a string, n int) {}\nfunc H(s string) { sink = new(O); new(O).F(s, 1) }"},
			funcs: []string{"main.(*T).F", promoted}, changed: []string{"main.H"}, leave: []string{promoted, "main.H"}},
		{name: "a closure of it is kept", src: [2]string{
			"func F(a string) { hs = append(hs, func(string) { println(a) }) }\nfunc H(s string) { F(s) }",
			"func F(a string, n int) { hs = append(hs, func(string) { println(a, n) }) }\nfunc H(s string) { F(s, 1) }"},
			changed: []string{"main.H"}, leave: []string{"main.H"}, refused: []string{"main.F and closures that it made before would keep its old code"}},
		{name: "a closure of it goes on", src: [2]string{
			"func F(a string) { hs = append(hs, func(string) { println(a) }) }\nfunc H(s string) { F(s) }",
			"func F(a string, n int) { println(n); hs = append(hs, func(string) { println(a) }) }\nfunc H(s string) { F(s, 1) }"},
			changed: []string{"main.H"}, leave: []string{"main.H"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProgram(t, replaceDecls+tc.src[0]+"\n")
			v := p.save(replaceDecls + tc.src[1] + "\n")
			funcs := tc.funcs
			if funcs == nil {
				funcs = []string{"main.F"}
			}
			slices.Sort(funcs)
			if got := slices.Sorted(maps.Keys(v.replaced.Funcs)); !slices.Equal(got, funcs) {
				t.Errorf("replaced = %v, want %v", got, funcs)
			}
			if !slices.Equal(v.refused, tc.refused) {
				t.Errorf("refused = %q, want %q", v.refused, tc.refused)
			}
			if tc.refused != nil && tc.changed == nil {
				return
			}
			callers := slices.DeleteFunc(slices.Clone(v.res.Changed), func(f string) bool { return v.replaced.has(f) })
			if !slices.Equal(callers, tc.changed) {
				t.Errorf("changed = %v, want %v", callers, tc.changed)
			}
			for _, f := range v.res.Changed {
				if cause := v.replaced.Funcs[f]; v.replaced.has(f) && cause != f {
					t.Errorf("changed has %s, a wrapper for %s", f, cause)
				}
			}
			if !slices.Equal(v.leave(), tc.leave) {
				t.Errorf("leave = %v, want %v", v.leave(), tc.leave)
			}
			if len(v.res.Warnings) > 0 {
				t.Errorf("warnings = %q", v.res.Warnings)
			}
		})
	}
}

// main.main itself never returns.
func TestReplaceInMain(t *testing.T) {
	for _, call := range []string{"F(%s)", "go F(%s)", "defer F(%s)"} {
		src := "package main\nfunc F(a string%s) {}\nfunc main() { " + call + " }\n"
		v := newProgram(t, fmt.Sprintf(src, "", `"a"`)).save(fmt.Sprintf(src, ", n int", `"a", 1`))
		if want := "main.F called by main.main, which is still running"; !slices.Contains(v.refused, want) {
			t.Errorf("%s: refused = %q, want %q", call, v.refused, want)
		}
	}
	src := "package main\nfunc F(a string%s) {}\nfunc main() { go func() { F(%s) }() }\n"
	v := newProgram(t, fmt.Sprintf(src, "", `"a"`)).save(fmt.Sprintf(src, ", n int", `"a", 1`))
	if len(v.refused) > 0 || !slices.Equal(v.leave(), []string{"main.main.func1"}) {
		t.Errorf("a goroutine: refused = %q, leave = %v", v.refused, v.leave())
	}
}

// What earlier versions of the code refer to counts as well.
func TestReplaceAfterSaves(t *testing.T) {
	const f1, f2, f3 = "func F(a string) {}\n", "func F(a string, n int) {}\n", "func F(a string, n, m int) {}\n"
	for _, tc := range []struct {
		name    string
		saves   []string // the last one is judged
		leave   []string
		refused []string
	}{
		{"a call that is gone", []string{f1 + "func H(s string) { for { F(s) } }", f1 + "func H(s string) {}", f2 + "func H(s string) { }"},
			[]string{"main.H"}, nil},
		{"a caller that is gone", []string{f1 + "func H(s string) { G() }\nfunc G() { F(\"\") }", f1 + "func H(s string) {}", f2 + "func H(s string) { }"},
			[]string{"main.G", "main.H"}, nil},
		{"a value that is gone", []string{f1 + "func H(s string) { sink = F }", f1 + "func H(s string) {}", f2 + "func H(s string) { }"},
			nil, []string{"main.F which earlier code may still have as a value or in a closure"}},
		{"a closure that kept its code", []string{
			f1 + "func H(s string) { n := len(s); hs = append(hs, func(string) { F(s) }); println(n) }",
			f1 + "func H(s string) { n := len(s); hs = append(hs, func(string) { println(n) }); println(n) }",
			f2 + "func H(s string) { }"},
			nil, []string{"main.F which earlier code may still have as a value or in a closure"}},
		{"a closure with another number", []string{
			f1 + "func H(s string) { hs = append(hs, func(string) { F(s) }) }",
			f1 + "func H(s string) { hs = append(hs, func(string) { println(1) })\n\ths = append(hs, func(string) { F(s) }) }",
			f1 + "func H(s string) { hs = append(hs, func(string) { println(1) })\n\ths = append(hs, func(string) { println(s) }) }",
			f2 + "func H(s string) { hs = append(hs, func(string) { println(1) })\n\ths = append(hs, func(string) { println(s) }) }"},
			[]string{"main.H.func2"}, nil},
		{"a type that is gone, with a value receiver", []string{
			"type V int\nfunc (v V) F(a string) {}\nfunc H(s string) { sink = V(1) }", "func H(s string) {}",
			"type V int\nfunc (v V) F(a string, n int) {}\nfunc H(s string) { V(1).F(s, 1) }"},
			nil, []string{"main.V.F which earlier code may still have as a value or in a closure",
				"main.V.F called by main.(*V).F, which earlier code may still have as a value or in a closure"}},
		{"twice", []string{f1 + "func H(s string) { F(s) }", f2 + "func H(s string) { F(s, 1) }", f3 + "func H(s string) { F(s, 1, 2) }"},
			[]string{"main.H"}, nil},
		{"and back", []string{f1 + "func H(s string) { F(s) }", f2 + "func H(s string) { F(s, 1) }", f1 + "func H(s string) { F(s) }"},
			[]string{"main.H"}, nil},
		{"what called the version before counts no more", []string{
			f1 + "func H(s string) { F(s) }", f2 + "func H(s string) { }\nfunc G() { F(\"\", 1) }", f3 + "func H(s string) { }\nfunc G() { F(\"\", 1, 2) }"},
			[]string{"main.G"}, nil},
		{"removed, and back with another signature", []string{f1 + "func H(s string) { F(s) }", "func H(s string) {}", f2 + "func H(s string) { F(s, 1) }"},
			[]string{"main.H"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProgram(t, replaceDecls+tc.saves[0]+"\n")
			var v verdict
			for _, src := range tc.saves[1:] {
				if len(v.refused) > 0 {
					t.Fatalf("refused before the last save: %q", v.refused)
				}
				v = p.save(replaceDecls + src + "\n")
			}
			if !slices.Equal(v.refused, tc.refused) {
				t.Errorf("refused = %q, want %q", v.refused, tc.refused)
			}
			if tc.refused == nil && !slices.Equal(v.leave(), tc.leave) {
				t.Errorf("leave = %v, want %v", v.leave(), tc.leave)
			}
		})
	}
}

// A function that called the old version, and comes back as it was, must not be
// taken for the one the process has.
func TestReplaceCallerReturns(t *testing.T) {
	const f1, f2, g = "func F(a string) {}\n", "func F(a string) int { return 1 }\n", "func G() { F(\"\") }\n"
	p := newProgram(t, replaceDecls+f1+g+"func H(s string) { G() }\n")
	p.save(replaceDecls + f1 + "func H(s string) {}\n")
	v := p.save(replaceDecls + f2 + "func H(s string) {}\n")
	if !v.replaced.has("main.G") || len(v.refused) > 0 {
		t.Fatalf("replaced = %v, refused = %q", v.replaced.Funcs, v.refused)
	}
	v = p.save(replaceDecls + f2 + g + "func H(s string) { G() }\n")
	if !slices.Contains(v.res.Changed, "main.G") {
		t.Errorf("changed = %v, want main.G there", v.res.Changed)
	}
}

// A name can stand for a function that another package has.
func TestReplaceElsewhere(t *testing.T) {
	src := "package main\nimport _ \"unsafe\"\n//go:linkname F other.F\nfunc F(a string%s) {}\nfunc H() { F(%s) }\nfunc main() { H() }\n"
	v := newProgram(t, fmt.Sprintf(src, "", `"a"`)).save(fmt.Sprintf(src, ", n int", `"a", 1`))
	if want := []string{"main.F which has its code elsewhere (go:linkname or assembly)"}; !slices.Equal(v.refused, want) {
		t.Errorf("refused = %q, want %q", v.refused, want)
	}
	dir := t.TempDir()
	o := compilePkg(t, dir, "a", "lib", "package lib\nimport _ \"unsafe\"\n//go:linkname f example.com/app.F\nfunc f(string)\nfunc G() { f(\"\") }\n")
	d, err := ReadDynamic(o.File)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(d.Refers, "example.com/app.F") {
		t.Errorf("refers = %v", d.Refers)
	}
}
