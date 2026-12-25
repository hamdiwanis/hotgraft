//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// TestPrunedMethods uses methods that the linker left out of the program,
// because nothing in it could call them: its own, and some of net/url.
func TestPrunedMethods(t *testing.T) {
	const decls = `
type money struct{ cents int }

func (m money) String() string { return fmt.Sprintf("$%d.%02d", m.cents/100, m.cents%100) }

func (m money) split() (int, int8) { return m.cents / 100, int8(m.cents % 100) }

type order struct {
	total money
	Items map[string]money
}

var last = &order{total: money{1234}, Items: map[string]money{"tea": {250}}}

var link, _ = url.Parse("http://example.com/a?b=c")
`
	prog := func(value, more string) map[string]string {
		return map[string]string{"main.go": serve("\t\"net/url\"", value, decls+more)}
	}
	s := startOne(t, prog("last.total.cents, link.Host", ""))
	step(t, s, "print a type of the program", prog("last.total, link.Host", ""), Patched, "$12.34 example.com")
	step(t, s, "print a type that holds it", prog(`fmt.Sprintf("%v", last.Items)`, ""), Patched, "map[tea:$2.50]")
	step(t, s, "print a type of the standard library", prog("last.total.cents, link", ""), Patched, "1234 http://example.com/a?b=c")
	const splitter = "\ntype splitter interface{ split() (int, int8) }\n\nfunc parts(v any) string {\n\ta, b := v.(splitter).split()\n\treturn fmt.Sprint(a, \"-\", b)\n}\n"
	step(t, s, "a method that is not exported", prog("parts(last.total)", splitter), Patched, "12-34")
}

// TestLocalTypes: types that functions declare have numbers. Values that the
// program holds have to stay what they are when an edit gives a type another.
func TestLocalTypes(t *testing.T) {
	prog := func(before, page string) map[string]string {
		return map[string]string{"main.go": serve("\t\"sync\"", page, "var pool sync.Map\n"+before+`
func known() bool {
	type entry struct{ n int }
	v, _ := pool.LoadOrStore("a", &entry{5})
	e, ok := v.(*entry)
	return ok && e.n == 5
}

func init() {
	type entry struct{ n int }
	pool.Store("init", &entry{6})
}
`)}
	}
	const other = "\nfunc other() any {\n\ttype entry struct{ n int }\n\treturn &entry{7}\n}\n"
	s := startOne(t, prog("", "known()"))
	step(t, s, "no other type", prog("", `known(), "again"`), Patched, "true again")
	step(t, s, "a type before it", prog(other, "known()"), Restart, "true")
	step(t, s, "body", prog(other, `known(), fmt.Sprintf("%T", other())`), Patched, "true *main.entry")
}

// TestRenumberedConstants: a new name in front of others gives them other
// numbers, but what the program holds has the old ones.
func TestRenumberedConstants(t *testing.T) {
	prog := func(names ...string) map[string]string {
		cases := ""
		for _, n := range names {
			cases += "\tcase " + n + ":\n\t\treturn \"" + strings.ToLower(n) + "\"\n"
		}
		return map[string]string{"main.go": serve("", `fmt.Sprintf("%v %v", orders[0], orders[1])`, `
type Status int

const (
	Fresh Status = iota
	`+strings.Join(names, "\n\t")+`
)

func (s Status) String() string {
	switch s {
`+cases+`	}
	return "fresh"
}

var orders []Status

func init() { orders = append(orders, Shipped, Done) }
`)}
	}
	s := startOne(t, prog("Shipped", "Done"))
	step(t, s, "at the end", prog("Shipped", "Done", "Returned"), Patched, "shipped done")
	step(t, s, "gone again", prog("Shipped", "Done"), Patched, "shipped done")
	restarted(t, s, "back with another number", func() { save(t, s, prog("Shipped", "Done", "Lost", "Returned")) },
		"constants renumbered: main.Returned was 3, which is main.Lost now", "shipped done")
	restarted(t, s, "in the middle", func() { save(t, s, prog("Packed", "Shipped", "Done")) },
		"constants renumbered: main.Shipped was 1, which is main.Packed now", "shipped done")
	restarted(t, s, "gone from the middle", func() { save(t, s, prog("Shipped", "Done")) },
		"constants renumbered: main.Packed was 1, which is main.Shipped now", "shipped done")
}

// TestGenericTypes changes the layout of generic types that other packages
// have values of. The package that declares one has nothing of it in its object.
func TestGenericTypes(t *testing.T) {
	const (
		pair  = "type Pair[X any] struct{ A, B X }\n\nfunc (p *Pair[X]) First() X { return p.A }\n"
		node  = "\ntype Node[X any] struct {\n\tV X\n}\n\nfunc New[X any](x X) *Node[X] { return &Node[X]{V: x} }\n\nfunc (n *Node[X]) Show() any { return n.V }\n"
		box   = "\ntype Box[X any] struct{ In Inner[X] }\n\ntype Inner[X any] struct{ A, B X }\n\nfunc (in *Inner[X]) First() X { return in.A }\n"
		keep  = "\nfunc Keep[X any](old any, a, b X) (any, X) {\n\ttype row struct{ a, b X }\n\tif old == nil {\n\t\told = &row{a: a, b: b}\n\t}\n\treturn old, old.(*row).a\n}\n"
		array = "\ntype Array[X any] struct {\n\tpad [size]X\n\tV   X\n}\n\nfunc (a *Array[X]) Last() X { return a.V }\n"
		size  = "\nconst size = 1\n"
		// Nothing has an instance of these.
		unused = "\ntype Unused[X any] struct{ A, B X }\n\nfunc NewUnused[X any]() *Unused[X] { return &Unused[X]{} }\n\nfunc Version() int { return 1 }\n"
	)
	lib := pair + node + box + keep + array + size + unused
	prog := func(edit ...string) map[string]string {
		lib = strings.NewReplacer(edit...).Replace(lib)
		return map[string]string{"lib/lib.go": "package lib\n" + lib}
	}
	main := func(use string) string {
		return serve("\t\"example.com/app/lib\"\n\t\"example.com/app/mid\"", "page()", `
var pair lib.Pair[int]

var node = lib.New(7)

var kept any

func page() (s string) {
	if pair.A == 0 {
		pair.A, pair.B = 1, 2
	}
	a := 0
	`+use+`
	return fmt.Sprint(lib.Version(), pair.First(), node.Show(), mid.First(), a)
}
`)
	}
	const use = "kept, a = lib.Keep(kept, 5, 6)"
	files := prog()
	files["main.go"] = main(use)
	files["mid/mid.go"] = `package mid

import "example.com/app/lib"

var (
	box   lib.Box[int]
	array lib.Array[int]
)

func First() int {
	if box.In.A == 0 {
		box.In.A, box.In.B, array.V = 3, 4, 40
	}
	return box.In.First() + array.Last()
}
`
	s := startOne(t, files)
	step(t, s, "no instance, another name for the type parameter", prog("Unused[X any] struct{ A, B X }", "Unused[X any] struct{ B, A X }", "return 1", "return 2",
		pair, "// Pair has two.\ntype Pair[T any] struct {\n\tA T // the first\n\tB T\n}\n\nfunc (p *Pair[T]) First() T { return p.A }\n"), Patched, "2 1 7 43 5")
	step(t, s, "fields swapped", prog("\tA T // the first\n\tB T\n", "\tB, A T\n"), Restart, "2 1 7 43 5")
	step(t, s, "a field before the others", prog("\tV X\n}\n\nfunc New", "\tN [4]int\n\tV X\n}\n\nfunc New"), Restart, "2 1 7 43 5")
	step(t, s, "in a type of a third package", prog("Inner[X any] struct{ A, B X }", "Inner[X any] struct{ B, A X }"), Restart, "2 1 7 43 5")
	step(t, s, "declared in a function", prog("row struct{ a, b X }", "row struct{ b, a X }"), Restart, "2 1 7 43 5")
	step(t, s, "a constant", prog("size = 1", "size = 2"), Restart, "2 1 7 43 5")

	// The process still has a value of a type that is gone from the source.
	was := strings.Replace(keep, "a, b X }", "b, a X }", 1)
	step(t, s, "not used any more", map[string]string{"main.go": main("")}, Patched, "2 1 7 43 0")
	step(t, s, "gone", prog(was, "", "return 2", "return 3"), Patched, "3 1 7 43 0")
	step(t, s, "back with other fields", prog("\nconst size = 2\n", "\nconst size = 2\n"+keep), NoChange, "3 1 7 43 0")
	step(t, s, "used again", map[string]string{"main.go": main(use)}, Restart, "3 1 7 43 5")
}
