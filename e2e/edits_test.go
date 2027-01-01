//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

// serve returns serverMain with the imports and what the page shows filled in,
// followed by more declarations.
func serve(imports, value, decls string) string {
	if imports != "" {
		imports = "\n" + imports + "\n"
	}
	return strings.Replace(strings.Replace(serverMain, "%s)", imports+")", 1), "%s", value, 1) + "\n" + decls
}

// save writes whole files, as saves.
func save(t *testing.T, s *Session, files map[string]string) {
	t.Helper()
	var order []string
	paths := map[string]string{}
	for p, data := range files {
		p = filepath.Join(s.dir, p)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		order, paths[p] = append(order, p), data
	}
	writeTogether(t, s.cmd.Process, order, paths)
}

// step saves files and checks hgo's verdict and the page.
func step(t *testing.T, s *Session, name string, files map[string]string, want Verdict, page string) {
	t.Helper()
	save(t, s, files)
	v, detail := s.Verdict()
	if v != want {
		t.Fatalf("%s: %s %s, want %s", name, v, detail, want)
	}
	if got := s.Body("/"); got != page+"\n" {
		t.Fatalf("%s (%s): the page is %q, want %q", name, v, got, page)
	}
}

func startOne(t *testing.T, files map[string]string) *Session {
	t.Helper()
	dir := t.TempDir()
	if files["go.mod"] == "" {
		files["go.mod"] = "module example.com/app\n\ngo 1.25\n"
	}
	writeFiles(t, dir, files)
	addr := freeAddr(t)
	return Start(t, dir, ".", addr, addr)
}

// removePackage saves files and deletes the package in the folder pkg, as one
// save.
func removePackage(t *testing.T, hgo *os.Process, dir, pkg string, files map[string]string) {
	t.Helper()
	defer pause(t, hgo)()
	for p, data := range files {
		writeAtomic(t, filepath.Join(dir, p), data)
	}
	err := os.RemoveAll(filepath.Join(dir, pkg))
	// Windows does not delete a file while someone, such as hgo, reads it.
	for i := 0; err != nil && runtime.GOOS == "windows" && i < 100; i++ {
		time.Sleep(10 * time.Millisecond)
		err = os.RemoveAll(filepath.Join(dir, pkg))
	}
	if err != nil {
		t.Fatal(err)
	}
}

// TestRemovedPackage deletes a package that the program imports. Without the
// import it is not part of the program any more, whatever is in its folder.
func TestRemovedPackage(t *testing.T) {
	with := func(v string) string { return serve(`	"example.com/app/internal/name"`, `"`+v+` "+name.Get()`, "") }
	without := func(v string) string { return serve("", `"`+v+` alone"`, "") }
	pkg := func(v string) string { return "package name\n\nfunc Get() string { return \"" + v + "\" }\n" }
	const file = "internal/name/name.go"

	s := startOne(t, map[string]string{"main.go": with("v1"), file: pkg("name 1")})
	removed := func(name string, files map[string]string, want Verdict, page string) {
		t.Helper()
		removePackage(t, s.cmd.Process, s.dir, "internal", files)
		if v, detail := s.Verdict(); v != want {
			t.Fatalf("%s: %s %s, want %s", name, v, detail, want)
		}
		if got := s.Body("/"); got != page+"\n" {
			t.Fatalf("%s: the page is %q, want %q", name, got, page)
		}
	}
	removed("with its import", map[string]string{"main.go": without("v2")}, Patched, "v2 alone")
	step(t, s, "the save after that", map[string]string{"main.go": without("v3")}, Patched, "v3 alone")
	step(t, s, "back, without an import", map[string]string{file: pkg("name 2")}, NoChange, "v3 alone")
	step(t, s, "broken, without an import", map[string]string{file: pkg("name 3") + "}"}, NoChange, "v3 alone")
	step(t, s, "broken and imported", map[string]string{"main.go": with("v4")}, Refused, "v3 alone")
	step(t, s, "put right", map[string]string{file: pkg("name 4")}, Patched, "v4 name 4")
	removed("without its import", nil, Refused, "v4 name 4")
	step(t, s, "the import too", map[string]string{"main.go": without("v5")}, Patched, "v5 alone")
}

// TestPlugin edits a program that imports package plugin. Its linker gives
// functions two names, and shortens those of types.
func TestPlugin(t *testing.T) {
	const imports = `	"os/signal"
	"plugin"
	"example.com/app/pair"`
	const decls = `
type key struct{ a, b string }

var seen = map[any]int{}

func open() string {
	if _, err := plugin.Open("none.so"); err == nil {
		return "opened"
	}
	signal.Ignore()
	return "no plugin"
}
`
	prog := func(page string) string { return serve(imports, "page()", decls+"\nfunc page() string { "+page+" }\n") }
	pkg := func(sep string) string {
		return "package pair\n\ntype Of[A comparable, B any] struct {\n\tA A\n\tB B\n}\n\nfunc (p Of[A, B]) Less(o Of[A, B], less func(a, b A) bool) bool { return p.A == o.A || less(p.A, o.A) }\n\nfunc Sep() string { return \"" + sep + "\" }\n"
	}
	s := startOne(t, map[string]string{
		"main.go":      prog(`seen[key{"a", "b"}]++; return fmt.Sprint("v1 ", open(), pair.Sep(), seen[key{"a", "b"}])`),
		"pair/pair.go": pkg(" 1 "),
	})
	step(t, s, "a function", map[string]string{"main.go": prog(`seen[key{"a", "b"}]++; return fmt.Sprint("v2 ", open(), pair.Sep(), seen[key{"a", "b"}])`)}, Patched, "v2 no plugin 1 2")
	step(t, s, "one of another package", map[string]string{"pair/pair.go": pkg(" 2 ")}, Patched, "v2 no plugin 2 3")
	step(t, s, "types that are new to the program", map[string]string{"main.go": prog(`
	type longer struct{ name, and, more string; n [3]int }
	seen[longer{name: "x"}]++
	seen[struct{ key; n int }{key{"a", "b"}, 1}]++
	p := pair.Of[key, map[string]longer]{A: key{"a", "b"}, B: map[string]longer{"y": {n: [3]int{1, 2, 3}}}}
	_, isKey := any(p.A).(key)
	_, isOld := any(seen).(map[any]int)
	return fmt.Sprint("v3 ", len(seen), seen[longer{name: "x"}], seen[key{"a", "b"}], isKey, isOld, p.Less(p, nil), p.B["y"].n)`)}, Patched, "v3 3 1 3 true true true [1 2 3]")
}

// TestUnusedClosures removes the first closure of a function that nothing calls,
// so that the others get other names. None of them is in the program.
func TestUnusedClosures(t *testing.T) {
	prog := func(page, first, last string) string {
		return serve("", page, "\nfunc idle() []func() string {\n\treturn []func() string{\n"+first+"\t\tfunc() string { return \"b\" },\n\t\tfunc() string { return \""+last+"\" },\n\t}\n}\n")
	}
	const first = "\t\tfunc() string { return \"a\" },\n"
	s := startOne(t, map[string]string{"main.go": prog(`"v1"`, first, "c1")})
	step(t, s, "the first closure removed", map[string]string{"main.go": prog(`"v1"`, "", "c1")}, Patched, "v1")
	step(t, s, "another function", map[string]string{"main.go": prog(`"v2"`, "", "c1")}, Patched, "v2")
	step(t, s, "the first use", map[string]string{"main.go": prog(`"v3 " + idle()[0]() + idle()[1]()`, "", "c1")}, Patched, "v3 bc1")
	step(t, s, "the first closure back", map[string]string{"main.go": prog(`"v3 " + idle()[0]() + idle()[1]()`, first, "c2")}, Patched, "v3 ab")
	step(t, s, "a use of the last", map[string]string{"main.go": prog(`"v4 " + idle()[2]()`, first, "c2")}, Patched, "v4 c2")
}

// TestClosures edits closures that exist already, made at startup: they must
// run their own new code with their own variables, or keep the old.
func TestClosures(t *testing.T) {
	prog := func(first, second string) map[string]string {
		return map[string]string{"main.go": serve("", "page()", `
var made []func() string

func add(a, b string, n int) {
`+first+`	made = append(made, func() string { `+second+` })
}

func page() (s string) {
	for _, f := range made {
		s += f() + ";"
	}
	return s
}

func init() { add("a", "b", 1) }
`)}
	}
	s := startOne(t, prog("", `return "v1 " + a`))
	step(t, s, "body", prog("", `return "v2 " + a`), Patched, "v2 a;")
	step(t, s, "another captured variable", prog("", `return "v3 " + b`), Patched, "v2 a;")
	if _, ok := s.Wait(regexp.MustCompile("closures already created by main.add keep their old code"), 5*time.Second); !ok {
		t.Error("hgo did not say that existing closures keep their code")
	}
	step(t, s, "after that", prog("", `return "v4 " + b`), Patched, "v2 a;")

	s = startOne(t, prog("", `return "v1 " + a`))
	const logger = "\tlog := func() string { return \"log\" }\n\t_ = log()\n"
	step(t, s, "a closure put before it", prog(logger, `return "v2 " + a`), Patched, "v1 a;")
	s = startOne(t, prog("", `return "v1 " + a`))
	step(t, s, "a closure put before it, itself unchanged", prog(logger, `return "v1 " + a`), Patched, "v1 a;")
	step(t, s, "then changed", prog(logger, `return "v2 " + a`), Patched, "v2 a;")
	step(t, s, "the first one removed", prog("", `return "v2 " + a`), Patched, "v2 a;")
	step(t, s, "and changed again", prog("", `return "v3 " + a`), Patched, "v3 a;")
}

// TestGenerics edits a generic function that another package uses.
func TestGenerics(t *testing.T) {
	lib := func(decls string) map[string]string {
		return map[string]string{"lib/lib.go": "package lib\n\n" + decls}
	}
	s := startOne(t, map[string]string{
		"main.go":    serve("\t\"example.com/app/lib\"", `lib.Join([]int{1, 2}), lib.Join([]string{"a", "b"})`, ""),
		"lib/lib.go": lib("import \"fmt\"\n\nfunc Join[T any](xs []T) (s string) {\n\tfor _, x := range xs {\n\t\ts += fmt.Sprint(x, \",\")\n\t}\n\treturn s\n}\n")["lib/lib.go"],
	})
	step(t, s, "body", lib("import \"fmt\"\n\nfunc Join[T any](xs []T) (s string) {\n\tfor _, x := range xs {\n\t\ts += fmt.Sprint(x, \"+\")\n\t}\n\treturn s\n}\n"), Patched, "1+2+ a+b+")
	// The new body needs to know more about T than callers pass.
	step(t, s, "other uses of the type parameter", lib("import \"fmt\"\n\nfunc Join[T any](xs []T) (s string) {\n\treturn fmt.Sprintf(\"%T\", map[string]T{})\n}\n"), Restart, "map[string]int map[string]string")
}

// TestLargeMap changes a map literal that is too large for the compiler to
// build in place: a function of its own fills it, at startup.
func TestLargeMap(t *testing.T) {
	prog := func(v string) map[string]string {
		var sb strings.Builder
		for i := range 40 {
			fmt.Fprintf(&sb, "\t%d: %q,\n", i, fmt.Sprint(v, i))
		}
		return map[string]string{"main.go": serve("", "table[7]", "var table = map[int]string{\n"+sb.String()+"}\n")}
	}
	s := startOne(t, prog("a"))
	step(t, s, "values", prog("b"), Patched, "b7")
}

// TestComeBack removes declarations and puts them back changed: the process
// still has the old ones.
func TestComeBack(t *testing.T) {
	prog := func(value, decls string) map[string]string {
		return map[string]string{"main.go": serve("", value, decls)}
	}
	s := startOne(t, prog("limit()", "func limit() int { return 5 }\n"))
	step(t, s, "function removed", prog("7", ""), Patched, "7")
	step(t, s, "function back, changed", prog("limit() + 1", "func limit() int { return 50 }\n"), Patched, "51")
	step(t, s, "function changed", prog("limit() + 1", "func limit() int { return 60 }\n"), Patched, "61")
	step(t, s, "function removed again", prog("7", ""), Patched, "7")
	step(t, s, "a variable in its place", prog("limit", "var limit [2]int\n"), Restart, "[0 0]")
	step(t, s, "variable removed", prog("8", ""), Patched, "8")
	step(t, s, "a function in its place", prog("limit()", "func limit() int { return 9 }\n"), Restart, "9")
	step(t, s, "a type", prog(`fmt.Sprintf("%+v", T{1})`, "type T struct{ A int }\n"), Patched, "{A:1}")
	step(t, s, "type removed", prog("10", ""), Patched, "10")
	step(t, s, "type back with other fields", prog(`fmt.Sprintf("%+v", T{"x", 2})`, "type T struct {\n\tB string\n\tC int\n}\n"), Restart, "{B:x C:2}")
}

// TestNewPackage: a package the program gets by a patch is watched like the
// others, also if it did not compile at first.
func TestNewPackage(t *testing.T) {
	s := startOne(t, map[string]string{"main.go": serve("", `"none"`, "")})
	lib := func(body string) string { return "package lib\n\nfunc Name() string { " + body + " }\n" }
	step(t, s, "import it", map[string]string{"lib/lib.go": lib(`return "v1"`), "main.go": serve("\t\"example.com/app/lib\"", "lib.Name()", "")}, Patched, "v1")
	step(t, s, "edit it", map[string]string{"lib/lib.go": lib(`return "v2"`)}, Patched, "v2")
	step(t, s, "import a broken one", map[string]string{"sub/sub.go": "package sub\n\nconst Name = missing\n",
		"main.go": serve("\t\"example.com/app/lib\"\n\t\"example.com/app/sub\"", "lib.Name() + sub.Name", "")}, Refused, "v2")
	step(t, s, "fix it", map[string]string{"sub/sub.go": "package sub\n\nconst Name = \"+sub\"\n"}, Patched, "v2+sub")
}

// TestLinkedFolder runs a program from a folder that is known by a symbolic
// link, as a shell does after cd link.
func TestLinkedFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(t.TempDir(), dir); err != nil {
		t.Skip(err) // Windows wants a privilege for it
	}
	files := func(name string) map[string]string {
		return map[string]string{
			"go.mod":             "module example.com/app\n\ngo 1.25\n",
			"cmd/server/main.go": serve("\t\"example.com/app/store\"", "store.Name()", ""),
			"store/store.go":     "package store\n\nfunc Name() string { return " + name + " }\n",
		}
	}
	writeFiles(t, dir, files(`"one"`))
	t.Setenv("PWD", dir)
	addr := freeAddr(t)
	s := Start(t, dir, "cmd/server", addr, addr)
	s.dir = dir
	mustPatch(t, s, files(`"two"`))
	if got := s.Body("/"); got != "two\n" {
		t.Errorf("after the patch: %q", got)
	}
}

// TestSlowStart: a program whose packages take long to initialize is waited
// for, and a save meanwhile is not lost.
func TestSlowStart(t *testing.T) {
	db := func(wait, name string) string {
		return "package db\n\nimport \"time\"\n\nvar Conn = connect(" + wait + ", \"" + name + "\")\n\nfunc connect(d time.Duration, name string) string { time.Sleep(d); return name }\n"
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":   "module example.com/app\n\ngo 1.25\n",
		"main.go":  serve("\t\"example.com/app/db\"", "db.Conn", ""),
		"db/db.go": db("7*time.Second", "one"),
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	if got := s.Body("/"); got != "one\n" {
		t.Fatalf("after a slow start: %q", got)
	}
	// Saved while the program that the first save restarts is starting.
	save(t, s, map[string]string{"db/db.go": db("7*time.Second+1", "two")})
	time.Sleep(3 * time.Second)
	save(t, s, map[string]string{"db/db.go": db("0", "three")})
	if v, detail := s.Verdict(); v != Restart {
		t.Fatalf("%s %s, want a restart", v, detail)
	}
	if got := s.Body("/"); got != "three\n" {
		t.Errorf("after a save during the start: %q, want \"three\\n\"", got)
	}
}

// TestVendor runs a program with a vendor folder. The dependency exists
// nowhere else, so this fails if anything else is used.
func TestVendor(t *testing.T) {
	files := map[string]string{
		"go.mod":                        "module example.com/app\n\ngo 1.25\n\nrequire example.com/dep v1.0.0\n",
		"main.go":                       serve("\t\"example.com/dep\"\n\t\"example.com/app/own\"", "dep.Name(), own.Name()", ""),
		"own/own.go":                    "package own\n\nfunc Name() string { return \"own v1\" }\n",
		"vendor/modules.txt":            "# example.com/dep v1.0.0\n## explicit; go 1.25\nexample.com/dep\n",
		"vendor/example.com/dep/dep.go": "package dep\n\nfunc Name() string { return \"dep\" }\n",
	}
	want := files["vendor/modules.txt"]
	s := startOne(t, files)
	step(t, s, "own package", map[string]string{"own/own.go": "package own\n\nfunc Name() string { return \"own v2\" }\n"}, Patched, "dep own v2")
	step(t, s, "more of the dependency in the program", map[string]string{"main.go": serve("\t\"example.com/dep\"\n\t\"example.com/app/own\"", "own.Name(), dep.Name()", "")}, Patched, "own v2 dep")
	if b, _ := os.ReadFile(filepath.Join(s.dir, "vendor", "modules.txt")); string(b) != want {
		t.Errorf("vendor/modules.txt was changed:\n%s", b)
	}
}

// TestDependency edits a module that a replace directive takes from another
// folder. Its code is not watched, but no patch may be built against
// something else than the program has.
func TestDependency(t *testing.T) {
	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		"dep/go.mod":  "module example.com/dep\n\ngo 1.25\n",
		"dep/dep.go":  "package dep\n\ntype T struct{ A, B int }\n\nfunc New() T { return T{A: 1, B: 2} }\n",
		"app/go.mod":  "module example.com/app\n\ngo 1.25\n\nrequire example.com/dep v0.0.0\n\nreplace example.com/dep => ../dep\n",
		"app/main.go": serve("\t\"example.com/dep\"", `"v1", dep.New().B`, ""),
	})
	addr := freeAddr(t)
	s := Start(t, filepath.Join(root, "app"), ".", addr, addr)
	save(t, s, map[string]string{"../dep/dep.go": "package dep\n\ntype T struct{ X, A, B int }\n\nfunc New() T { return T{A: 1, B: 2} }\n"})
	step(t, s, "the program after its dependency", map[string]string{"main.go": serve("\t\"example.com/dep\"", `"v2", dep.New().B`, "")}, Patched, "v2 2")
	// What the go command reports now, for another import, is not what the
	// program was built from.
	step(t, s, "and another import", map[string]string{"main.go": serve("\t\"example.com/dep\"\n\t\"strings\"", `strings.ToUpper("v2"), dep.New().B`, "")}, Restart, "V2 2")
	if !strings.Contains(s.Log(), "dependency changed: example.com/dep") {
		t.Error("hgo did not say why it restarted")
	}
	step(t, s, "a patch after that", map[string]string{"main.go": serve("\t\"example.com/dep\"", `"v3", dep.New().B`, "")}, Patched, "v3 2")
}

// TestEditorFiles: lock files and files that go build ignores change nothing.
func TestEditorFiles(t *testing.T) {
	s := startOne(t, map[string]string{"main.go": serve("", `"v1"`, "")})
	writeFiles(t, s.dir, map[string]string{"_draft.go": "not Go", ".#main.go": "user@host.123"})
	step(t, s, "with them there", map[string]string{"main.go": serve("", `"v2"`, "")}, Patched, "v2")
	if n := strings.Count(s.Log(), "hgo ✓ patched"); n != 1 {
		t.Errorf("hgo patched %d times, want once:\n%s", n, s.Log())
	}
}

// TestBusy patches a function that goroutines call without a pause, giving it
// an argument that it ignored before: one of them is always about to enter it
// with only the registers the old version needs.
func TestBusy(t *testing.T) {
	prog := func(body string) map[string]string {
		return map[string]string{"main.go": serve("\t\"sync/atomic\"", "seen.Load(), bad.Load()", `
type job struct{ id, weight int }

var seen, bad atomic.Int64

func init() {
	for i := range 4 {
		go func() {
			j := &job{i, 3}
			for {
				if n := handle(j); n != 2 && n != 4 {
					bad.Add(1)
				}
			}
		}()
	}
}

func sub() int { return leaf() }

func leaf() int { return 1 }

func handle(j *job) int { `+body+` }
`)}
	}
	s := startOne(t, prog("seen.Store(1); return sub() + 1"))
	for range 5 {
		step(t, s, "reads its argument", prog("seen.Store(int64(j.weight)); return sub() + j.weight"), Patched, "3 0")
		step(t, s, "ignores it", prog("seen.Store(1); return sub() + 1"), Patched, "1 0")
	}
}
