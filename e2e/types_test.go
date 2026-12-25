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
