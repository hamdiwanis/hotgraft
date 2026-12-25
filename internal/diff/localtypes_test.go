package diff

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/goloader/link"
)

const localsProg = `package main

type outer struct{ n int }

func f[T any](x T) any {
	type row struct{ x T }
	return row{x}
}

type (
	R struct{}
	G[T any] struct{}
)

func (*R) M(ch chan int) (out []any) {
	type row struct{ n int }
	type alias = row
	if v := func() any { type row [2]int; return row{} }(); v != nil {
		type cond string
		out = append(out, cond("x"), v)
	}
	switch v := any(out).(type) {
	case nil:
		type c1 int8
		return append(out, c1(1))
	case []any:
		type c2 int16
		return append(v, c2(2))
	}
	select {
	case <-ch:
		type s1 int32
		return append(out, s1(1))
	default:
	}
	for range 3 {
		type l1 int64
		out = append(out, l1(1))
	}
	return append(out, alias{1})
}

func (G[T]) M(x T) any {
	type row struct{ y T }
	return row{x}
}

var v = func() any { type inVar uint8; return inVar(1) }

func init() { type a uint16; println(any(a(1)) == v()) }

func main() { println(f(1), f(""), new(R).M(nil), G[int]{}.M(1)) }
`

// The numbers are those in the symbol names.
func TestLocalTypes(t *testing.T) {
	dir := t.TempDir()
	o := compile(t, dir, "a", localsProg)
	types, err := LocalTypes([]string{filepath.Join(dir, "a.go")})
	if err != nil {
		t.Fatal(err)
	}
	syms, err := link.ReadObjSymbols(o.File, "main")
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{} // without type arguments: row[int]·3 is row·3
	for name := range syms {
		if name, ok := strings.CutPrefix(name, "type:main."); ok {
			if i := strings.IndexByte(name, '['); i >= 0 {
				name = name[:i] + name[strings.LastIndexByte(name, ']')+1:]
			}
			names[name] = true
		}
	}
	for key, l := range types {
		if name := l.Name + "·" + string(rune('0'+l.Number%10)); l.Number < 10 && !names[name] || l.Number >= 10 && !names[l.Name+"·1"+string(rune('0'+l.Number%10))] {
			t.Errorf("%s: the object has no %s: %v", key, name, slices.Sorted(maps.Keys(names)))
		}
	}
	if len(types) != 11 {
		t.Errorf("%d types, want 11: %v", len(types), types)
	}
}

func TestRenumbered(t *testing.T) {
	locals := func(src string) map[string]LocalType {
		t.Helper()
		f := filepath.Join(t.TempDir(), "a.go")
		if err := os.WriteFile(f, []byte("package p\n"+src), 0o600); err != nil {
			t.Fatal(err)
		}
		m, err := LocalTypes([]string{f})
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	const (
		a  = "func a() { type row struct{} }\n"
		b  = "func b() { type row struct{} }\n"
		c  = "func c() { type col struct{} }\n"
		i  = "func init() { type row struct{} }\n"
		b2 = "func b() { { type row struct{} }; type row struct{} }\n"
	)
	for _, tc := range []struct{ name, old, new, want string }{
		{"same", a + b, a + "// x\n" + b, ""},
		{"added after", a, a + b + c, ""},
		{"added before", a, c + a, "row"},
		{"removed before", c + a + b, a + b, "row"},
		{"removed after", a + c, a, ""},
		{"moved", a + b, b + a, "row"},
		{"another function's", a, b, "row"},
		{"another of the name in the function", b, b2, "row"},
		{"back to one", b2, b, "row"},
		{"in init functions", i + a + i, i + "func z() {}\n" + a + i, ""},
		{"another init function's", i, "func init() {}\n" + i, "row"},
		{"alias", a, "func z() { type row = int }\n" + a, ""},
		{"of the package", a, "type row int\n" + a, ""},
	} {
		if got := strings.Join(Renumbered(locals(tc.old), locals(tc.new)), " "); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
