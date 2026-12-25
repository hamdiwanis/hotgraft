package diff

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// constsIn returns the constants of a package with the files in srcs, each
// without its package clause, that can import those in archives.
func constsIn(t *testing.T, archives map[string]string, srcs ...string) Constants {
	t.Helper()
	dir := t.TempDir()
	var files []string
	for i, src := range srcs {
		files = append(files, filepath.Join(dir, fmt.Sprintf("%d.go", i)))
		if err := os.WriteFile(files[i], []byte("package p\n\n"+src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c, err := ConstantsIn(files, archives)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConstantsRenumbered(t *testing.T) {
	// status has the constants in names, of which some have a value of their own.
	status := func(names ...string) string {
		return "type Status int\n\nconst (\n\t" + strings.Replace(strings.Join(names, "\n\t"), names[0], names[0]+" Status = iota", 1) + "\n)\n"
	}
	was := status("New", "Shipped", "Done")
	flags := func(names ...string) string {
		return strings.Replace(status(names...), "= iota", "= 1 << iota", 1)
	}
	plain := func(names ...string) string {
		return strings.Replace(status(names...), " Status = iota", " = iota", 1)
	}
	const kinds = "type Kind string\n\nconst Open Kind = %q\n\nconst Closed, Gone = Kind(%q), Kind(%q)\n"
	const local = "type T struct{}\n\nfunc (*T) next(n int) int {\n\tconst (\n\t\t%s = iota\n\t\tbusy\n\t)\n\tif n == busy {\n\t\treturn idle\n\t}\n\treturn n\n}\n"
	for _, tc := range []struct {
		name string
		want string // the name, its value and the other name
		srcs []string
	}{
		{"nothing", "", []string{was, was}},
		{"in the middle", "Shipped 1 Packed", []string{was, status("New", "Packed", "Shipped", "Done")}},
		{"in front", "New 0 None", []string{was, status("None", "New", "Shipped", "Done")}},
		{"in front of the last", "Done 2 Packed", []string{was, status("New", "Shipped", "Packed", "Done")}},
		{"at the end", "", []string{was, status("New", "Shipped", "Done", "Returned")}},
		{"the last is gone", "", []string{was, status("New", "Shipped")}},
		{"renamed", "", []string{was, status("New", "Sent", "Done")}},
		{"the last one's place taken by another", "", []string{was, status("New", "Shipped"), status("New", "Shipped", "Returned")}},
		{"swapped", "Shipped 1 Done", []string{was, status("New", "Done", "Shipped")}},
		{"gone from the middle", "Shipped 1 Done", []string{was, status("New", "Done")}},
		{"gone, its number skipped", "", []string{was, status("New", "_", "Done")}},
		{"the number skipped before", "", []string{status("New", "_", "Done"), was}},
		{"skips one before the last", "Done 2 _", []string{was, status("New", "Shipped", "_", "Done")}},
		{"counts from 1", "New 0 _", []string{was, status("_", "New", "Shipped", "Done")}},
		{"all move out of the way", "", []string{was, strings.Replace(was, "= iota", "= iota + 10", 1)}},
		{"a count at the end", "numStatus 2 Shipped", []string{status("New", "Done", "numStatus"), status("New", "Done", "Shipped", "numStatus")}},
		{"flag in front", "Shipped 2 Packed", []string{flags("New", "Shipped", "Done"), flags("New", "Packed", "Shipped", "Done")}},
		{"flag at the end", "", []string{flags("New", "Shipped", "all = 1<<iota - 1"), flags("New", "Shipped", "Done", "all = 1<<iota - 1")}},
		{"no type", "Shipped 1 Packed", []string{plain("New", "Shipped"), plain("New", "Packed", "Shipped")}},
		{"no type, another block", "", []string{plain("A", "B") + "\nconst X, Y = iota + 2, 3\n", plain("A", "B", "C") + "\nconst X, Y = iota + 5, 3\n"}},
		{"another type in the block", "", []string{status("New", "Shipped", "size = 2"), status("New", "Shipped", "Done", "size = 3")}},
		{"an alias", "", []string{was + "\nconst Default = New\n", was + "\nconst Default = Shipped\n", was + "\nconst Default = New\n"}},
		{"without iota", "Low 10 High", []string{"type Level int\n\nconst Low, High Level = 10, 20\n", "type Level int\n\nconst Low, High Level = 5, 10\n"}},
		{"one of them", "", []string{"type Level int\n\nconst Low, High Level = 10, 20\n", "type Level int\n\nconst Low, High Level = 10, 30\n"}},
		{"limits", "", []string{"const limit, most = 5, 10\n", "const limit, most = 10, 20\n"}},
		{"type of another package", "", []string{"import \"time\"\n\nconst (\n\tshort = time.Second\n\tlong time.Duration = 2 * short\n)\n",
			"import \"time\"\n\nconst (\n\tshort = 2 * time.Second\n\tlong time.Duration = 2 * short\n)\n"}},
		{"strings", `Closed "b" Open`, []string{fmt.Sprintf(kinds, "a", "b", "c"), fmt.Sprintf(kinds, "b", "a", "c")}},
		{"string", "", []string{fmt.Sprintf(kinds, "a", "b", "c"), fmt.Sprintf(kinds, "a", "B", "c")}},
		{"in a method", "T.next.idle 0 T.next.none", []string{fmt.Sprintf(local, "idle"), fmt.Sprintf(local, "none = iota\n\t\tidle")}},

		// What the names were earlier in the process counts too.
		{"there and back", "", []string{was, status("New", "Shipped", "Done", "Returned"), was}},
		{"back with another number", "Done 2 Returned", []string{was, status("New", "Shipped"), status("New", "Shipped", "Returned", "Done")}},
		{"skipped again", "Sent 1 _", []string{status("New", "_", "Done"), status("New", "Sent", "Done"), status("New", "_", "Done", "Sent")}},
		{"another name for a while", "Done 2 Shipped", []string{was, status("New", "Sent", "Done"), status("New", "Sent"), status("New", "Sent", "Shipped")}},
		{"in a block that begins with another name now", "Shipped 1 Done", []string{plain("New", "Shipped", "Done"), plain("New", "_", "Done"), plain("Fresh", "_", "Done"), plain("Fresh", "Done")}},
		{"in two steps", "Low 10 High", []string{"type Level int\n\nconst Low, High Level = 10, 20\n", "type Level int\n\nconst Low, High Level = 5, 20\n",
			"type Level int\n\nconst Low, High Level = 5, 10\n"}},
	} {
		var c Constants
		for i, src := range tc.srcs {
			now := constsIn(t, nil, src)
			want := ""
			if i == len(tc.srcs)-1 {
				want = tc.want
			}
			name, value, owner := c.Renumbered(now)
			if got := strings.TrimSpace(name + " " + value + " " + owner); got != want {
				t.Errorf("%s, step %d: %q, want %q", tc.name, i, got, want)
			}
			c = c.With(now)
		}
	}
}

// TestConstantsIn has constants that depend on other files and packages.
func TestConstantsIn(t *testing.T) {
	files := []string{`import (
	"math"
	"time"
	"unicode/utf8"
)

type Code = code // the type is in the other file

const (
	first Code = base + iota
	second
)

const (
	low  = utf8.UTFMax + iota
	_
	high = float64(iota) / 4
	big  = math.MaxInt64 - iota
)

const timeout = 5 * time.Second

var names = [...]string{second - base: "two"}
`, `import "reflect"

type code uint8

type kind reflect.Kind

const base = code(len(names2))

var names2 = [3]string{}

const table = kind(reflect.Map)

func size() int {
	const n = 3
	type unit int
	const one unit = 1
	{
		const one unit = 2
	}
	return n * int(one)
}

var sizes = func() int { const a, b = iota, 'b'; return a }
`}
	cfg, err := os.ReadFile(importcfg(t))
	if err != nil {
		t.Fatal(err)
	}
	archives := map[string]string{}
	for l := range strings.Lines(string(cfg)) {
		if pkg, file, ok := strings.Cut(strings.TrimPrefix(strings.TrimSpace(l), "packagefile "), "="); ok {
			archives[pkg] = file
		}
	}
	var got []string
	for _, c := range constsIn(t, archives, files...) {
		got = append(got, fmt.Sprintf("%s %s %v %v %s", c.Name, c.Type, c.Own, c.Blocks, c.value()))
	}
	want := []string{
		"first code true [first] 3", "second code true [first] 4",
		"low untyped int false [low] 4", "_ untyped int false [low] 5", "high float64 false [low] 0.5", "big untyped int false [low] 9223372036854775804",
		"base code true [] 3", "table kind true [] 21",
		"size.one size.unit true [] 1", "size.one·2 size.unit true [] 2",
		"sizes.a untyped int false [sizes.a] 0", "sizes.b untyped rune false [sizes.a] 98",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The archives of a newer Go can have a format this program doesn't know.
	newer, err := os.ReadFile(archives["math"])
	if err != nil {
		t.Fatal(err)
	}
	version := bytes.Index(newer, []byte("\n$$B\n")) + len("\n$$B\nu")
	copy(newer[version:], []byte{0xff, 0, 0, 0})
	archives["math"] = filepath.Join(t.TempDir(), "math.a")
	if err := os.WriteFile(archives["math"], newer, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, archives := range map[string]map[string]string{"no archives": nil, "a newer one": archives} {
		var known []string
		for _, c := range constsIn(t, archives, files...) {
			known = append(known, c.Name)
		}
		if want := []string{"first", "second", "high", "base", "size.one", "size.one·2", "sizes.a", "sizes.b"}; !slices.Equal(known, want) {
			t.Errorf("%s: %q, want %q", name, known, want)
		}
	}
}
