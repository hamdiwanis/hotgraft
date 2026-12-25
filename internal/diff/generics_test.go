package diff

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"
)

// genericTypes returns the result of GenericTypes for the packages in src, by
// import path. A second file of a package has "+" behind its path.
func genericTypes(t *testing.T, src map[string]string, open ...string) map[string]map[string]string {
	t.Helper()
	dir := t.TempDir()
	files := map[string][]string{}
	for i, name := range slices.Sorted(maps.Keys(src)) {
		file := filepath.Join(dir, fmt.Sprintf("%d.go", i))
		if err := os.WriteFile(file, []byte(src[name]), 0o644); err != nil {
			t.Fatal(err)
		}
		pkg := path.Clean(name)
		if name[len(name)-1] == '+' {
			pkg = name[:len(name)-1]
		}
		files[pkg] = append(files[pkg], file)
	}
	pkgs := map[string]*Generics{}
	for pkg, list := range files {
		g, err := ReadGenerics(list)
		if err != nil {
			t.Fatal(err)
		}
		pkgs[pkg] = g
	}
	return GenericTypes(pkgs, open...)
}

func changedTypes(old, new map[string]map[string]string) (changed []string) {
	for pkg, types := range new {
		for name, now := range types {
			if was, ok := old[pkg][name]; ok && was != now {
				changed = append(changed, path.Base(pkg)+"."+name)
			}
		}
	}
	slices.Sort(changed)
	return changed
}

func TestGenericTypes(t *testing.T) {
	const (
		uses = "package main\n\nimport \"x/lib\"\n\nvar g lib.G[int]\n"
		pair = "type G[X any] struct{ A, B X }\n"
	)
	type src = map[string]string
	for _, tc := range []struct {
		name         string
		main         string // uses if empty
		old, new     string // of package lib; new is as old if empty
		others, then src
		want         []string
	}{
		{name: "fields swapped", old: pair, new: "type G[X any] struct{ B, A X }\n", want: []string{"lib.G"}},
		{name: "field added", old: pair, new: "type G[X any] struct{ A, B X; c bool }\n", want: []string{"lib.G"}},
		{name: "tag", old: pair, new: "type G[X any] struct{ A, B X `json:\"a\"` }\n", want: []string{"lib.G"}},
		{name: "embedded", old: "type G[X any] struct{ lib X }\ntype lib struct{}\n", new: "type G[X any] struct{ lib; X X }\ntype lib struct{}\n", want: []string{"lib.G"}},
		{name: "type parameters swapped", main: "package main\n\nimport \"x/lib\"\n\nvar g lib.G[int, bool]\n",
			old: "type G[X, Y any] struct{ A X; B Y }\n", new: "type G[Y, X any] struct{ A X; B Y }\n", want: []string{"lib.G"}},
		{name: "only the constructor is used", main: "package main\n\nimport \"x/lib\"\n\nfunc main() { x := lib.New(1); _ = x }\n",
			old: pair + "func New[X any](x X) *G[X] { return &G[X]{A: x} }\n",
			new: "type G[X any] struct{ B, A X }\nfunc New[X any](x X) *G[X] { return &G[X]{A: x} }\n", want: []string{"lib.G"}},
		{name: "in another generic type", main: "package main\n\nimport \"x/lib\"\n\nvar b lib.Box[int]\n",
			old: pair + "type Box[X any] struct{ G G[X] }\n", new: "type G[X any] struct{ B, A X }\ntype Box[X any] struct{ G G[X] }\n", want: []string{"lib.G"}},
		{name: "in a method of another one", main: "package main\n\nimport \"x/lib\"\n\nvar b lib.Box[int]\n",
			old: pair + "type Box[X any] struct{}\nfunc (Box[Y]) M() any { return G[Y]{} }\n",
			new: "type G[X any] struct{ B, A X }\ntype Box[X any] struct{}\nfunc (Box[Y]) M() any { return G[Y]{} }\n", want: []string{"lib.G"}},
		{name: "in a third package", main: "package main\n\nimport \"x/mid\"\n\nvar m = mid.Make[int]()\n",
			others: src{"x/mid": "package mid\n\nimport l \"x/lib\"\n\nfunc Make[X any]() any { return l.G[X]{} }\n"},
			old:    pair, new: "type G[X any] struct{ B, A X }\n", want: []string{"lib.G"}},
		{name: "dot import", main: "package main\n\nimport . \"x/lib\"\n\nvar g G[int]\n", old: pair, new: "type G[X any] struct{ B, A X }\n", want: []string{"lib.G"}},
		{name: "package with another name", main: "package main\n\nimport (\n\t\"fmt\"\n\t\"x/go-kit\"\n)\n\nvar g = fmt.Sprint(kit.G[int]{})\n",
			others: src{"x/go-kit": "package kit\n\ntype G[X any] struct{ A, B X }\n"}, then: src{"x/go-kit": "package kit\n\ntype G[X any] struct{ B, A X }\n"}, want: []string{"go-kit.G"}},

		{name: "constant", old: "const n = 1\n\nconst N = 2 * n\n\ntype G[X any] struct{ A [N]X }\n", new: "const n = 2\n\nconst N = 2 * n\n\ntype G[X any] struct{ A [N]X }\n", want: []string{"lib.G"}},
		{name: "constant in another package", old: "import \"x/k\"\n\ntype G[X any] struct{ A [k.N]X }\n",
			others: src{"x/k": "package k\n\nconst N = 1\n"}, then: src{"x/k": "package k\n\nconst N = 2\n"}, want: []string{"lib.G"}},
		{name: "iota", old: "const (\n\ta = iota + 1\n\tN\n)\n\ntype G[X any] struct{ A [N]X }\n", new: "const (\n\ta = iota + 1\n\tb\n\tN\n)\n\ntype G[X any] struct{ A [N]X }\n", want: []string{"lib.G"}},
		{name: "length of a variable", old: "var v = [...]int{1, 2}\n\ntype G[X any] struct{ A [len(v)]X }\n", new: "var v = [...]int{1, 2, 3}\n\ntype G[X any] struct{ A [len(v)]X }\n", want: []string{"lib.G"}},
		{name: "values of that variable", old: "var v = [...]int{1, 2}\n\ntype G[X any] struct{ A [len(v)]X }\n", new: "var v = [...]int{3, 4}\n\ntype G[X any] struct{ A [len(v)]X }\n"},
		{name: "alias", old: "type A = [2]int\n\ntype G[X any] struct{ A A }\n", new: "type A = []int\n\ntype G[X any] struct{ A A }\n", want: []string{"lib.G"}},
		{name: "generic alias of a constant", old: "const N = 1\n\ntype A[X any] = [N]X\n\ntype G[X any] struct{ A A[X] }\n", new: "const N = 2\n\ntype A[X any] = [N]X\n\ntype G[X any] struct{ A A[X] }\n", want: []string{"lib.G"}},
		{name: "constraint that lists types now", old: "type C interface{ M() }\n\ntype G[X C] struct{ A X }\n", new: "type C interface{ M(); ~*int | ~*bool }\n\ntype G[X C] struct{ A X }\n", want: []string{"lib.C", "lib.G"}},
		{name: "constraint that lists more types", old: "type C interface{ ~int }\n\ntype G[X C] struct{ A X }\n", new: "type C interface{ ~int | ~int8 }\n\ntype G[X C] struct{ A X }\n"},

		{name: "type in a generic function", main: "package main\n\nimport \"x/lib\"\n\nvar _ = lib.F[int]\n",
			old: "func F[X any]() any {\n\ttype row struct{ A, B X }\n\treturn row{}\n}\n", new: "func F[X any]() any {\n\ttype row struct{ B, A X }\n\treturn row{}\n}\n", want: []string{"lib.F.row"}},
		{name: "type in a method", main: "package main\n\nimport \"x/lib\"\n\nvar _ lib.T[int]\n",
			old: "type T[X any] struct{}\n\nfunc (T[X]) M() any {\n\tconst n = 1\n\ttype row [n]X\n\treturn row{}\n}\n", new: "type T[X any] struct{}\n\nfunc (T[Y]) M() any {\n\tconst n = 2\n\ttype row [n]Y\n\treturn row{}\n}\n", want: []string{"lib.T.M.row"}},
		{name: "type parameter of a method with a type renamed", main: "package main\n\nimport \"x/lib\"\n\nvar _ lib.T[int, int]\n",
			old: "type T[X, Y any] struct{}\n\nfunc (T[X, Y]) M() any {\n\ttype row struct{ X Y }\n\treturn row{}\n}\n", new: "type T[X, Y any] struct{}\n\nfunc (T[_, X]) M() any {\n\ttype row struct{ X X }\n\treturn row{}\n}\n"},
		{name: "type in a generic function nobody calls", old: pair + "func F[X any]() any {\n\ttype row struct{ A, B X }\n\treturn row{}\n}\n", new: pair + "func F[X any]() any {\n\ttype row struct{ B, A X }\n\treturn row{}\n}\n"},
		{name: "generic type in a function", old: pair + "func F() any {\n\ttype row[X any] struct{ A, B X }\n\treturn row[int]{}\n}\n", new: pair + "func F() any {\n\ttype row[X any] struct{ B, A X }\n\treturn row[int]{}\n}\n", want: []string{"lib.F.row"}},

		{name: "no instance", main: "package main\n\nimport \"x/lib\"\n\ntype G struct{ G int }\n\nfunc (G) New() {}\n\nvar _, _ = lib.F, G{G: 1}.G\n",
			old: pair + "func New[X any]() *G[X] { return nil }\n\nfunc (g *G[X]) M() *G[X] { return New[X]() }\n\nfunc F() {}\n",
			new: "type G[X any] struct{ B, A X }\nfunc New[X any]() *G[X] { return nil }\n\nfunc (g *G[X]) M() *G[X] { return New[X]() }\n\nfunc F() {}\n"},
		{name: "new type", old: pair, new: pair + "type H[X any] struct{ G G[X] }\n\nvar _ H[int]\n"},
		{name: "type parameter renamed", old: pair + "func (g *G[X]) M() X { return g.A }\n", new: "type G[T any] struct{ A, B T }\nfunc (g *G[E]) M() E { return g.A }\n"},
		{name: "written differently", old: "type G[X any] struct{ A, B X; C func(a, b byte) any; D (*int) }\n",
			new: "// G is generic.\ntype G[X interface{}] struct {\n\tA X // the first\n\n\t// B is\n\t// another one.\n\tB X\n\tC func(x uint8, _ uint8) (r interface{})\n\tD *int\n}\n"},
		{name: "another constant and a method", old: pair + "const N = 1\n", new: "const N = 2\n\n" + pair + "func (G[X]) M() {}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := src{"x": tc.main, "x/lib": "package lib\n\n" + tc.old}
			if tc.main == "" {
				before["x"] = uses
			}
			maps.Copy(before, tc.others)
			after := maps.Clone(before)
			if tc.new != "" {
				after["x/lib"] = "package lib\n\n" + tc.new
			}
			maps.Copy(after, tc.then)
			got := changedTypes(genericTypes(t, before), genericTypes(t, after))
			if !slices.Equal(got, tc.want) {
				t.Errorf("changed = %v, want %v\nbefore: %v\nafter: %v", got, tc.want, genericTypes(t, before), genericTypes(t, after))
			}
		})
	}

	// What other packages have an instance of is not known, or who they are.
	a := genericTypes(t, src{"x/lib": "package lib\n\n" + pair}, "x/lib")
	b := genericTypes(t, src{"x/lib": "package lib\n\n", "x/lib+": "package lib\n\ntype G[X any] struct{ B, A X }\n"}, "x/lib")
	if got := changedTypes(a, b); !slices.Equal(got, []string{"lib.G"}) {
		t.Errorf("changed in an open package = %v, want [lib.G]", got)
	}
}
