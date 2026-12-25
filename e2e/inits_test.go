//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// TestInits adds variables whose initial value has to be computed. A counter
// tells whether it is still the same process, and a list which initial values
// it computed.
func TestInits(t *testing.T) {
	decls := `
var visits = count("visits")

var started []string

func count(name string) int {
	started = append(started, name)
	return 0
}

func page() string {
	visits++
	return fmt.Sprint(visits, started, " ") + rest()
}
`
	prog := func(rest string) map[string]string {
		return map[string]string{"main.go": serve("\t\"regexp\"\n\t\"sync\"", "page()", "var _ sync.Mutex\n\nvar _ *regexp.Regexp\n"+decls+"\nfunc rest() string { return "+rest+" }\n")}
	}
	s := startOne(t, prog(`"start"`))
	decls += "\nvar word = regexp.MustCompile(`[a-z]+`)\n"
	step(t, s, "library", prog(`word.FindString("  abc 1")`), Patched, "2 [visits] abc")
	decls += `
type cache struct {
	mu sync.Mutex
	m  map[string]int
}

func newCache(size int) *cache { return &cache{m: make(map[string]int, size)} }

func (c *cache) hit(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.m[key]++
	return c.m[key]
}

var hits = newCache(size)

var size = double(4)

func double(n int) int { return 2 * n }
`
	step(t, s, "own functions, one after the other", prog(`fmt.Sprint(hits.hit("a"), size)`), Patched, "3 [visits] 1 8")
	step(t, s, "stay as they are", prog(`fmt.Sprint("hits ", hits.hit("a"), size)`), Patched, "4 [visits] hits 2 8")
	decls += `
var whole, frac = split(7, 2)

var _, err = fmt.Sscan("x", new(int))

func split(a, b int) (int, int) { return a / b, a % b }

type config struct{ port, limit int }

var conf = &config{port: double(40), limit: 5}
`
	step(t, s, "several at once", prog(`fmt.Sprint(hits.hit("a"), whole, frac, err, *conf)`), Patched, "5 [visits] 3 3 1 expected integer {80 5}")
	const mark = "\n// here\n"
	decls += mark + `
var table = map[string]func() string{
	"a": func() string { return "A" },
	"b": func() string { return "B" },
}
`
	step(t, s, "map of functions", prog(`table["a"]() + table["b"]()`), Patched, "6 [visits] AB")
	decls = strings.Replace(decls, `"A"`, `"Z"`, 1)
	step(t, s, "one of the functions", prog(`table["a"]() + table["b"]()`), Patched, "7 [visits] ZB")
	// The compiler numbers this function before those in the table.
	decls = strings.Replace(decls, mark, `
var first = wrap(func(s string) string { return s + "!" })

func wrap(f func(string) string) func(string) string {
	return func(s string) string { return "<" + f(s) + ">" }
}
`, 1)
	step(t, s, "a function before those", prog(`first(table["a"]() + table["b"]())`), Patched, "8 [visits] <ZB!>")
	decls = strings.NewReplacer(`"!"`, `"?"`, `"Z"`, `"C"`, `"B"`, `"D"`).Replace(decls)
	step(t, s, "all of the functions", prog(`first(table["a"]() + table["b"]())`), Patched, "9 [visits] <CD?>")
	decls += "\nvar large = map[int]string{\n"
	for i := range 100 {
		decls += fmt.Sprintf("\t%d: \"n%d\",\n", i, i)
	}
	decls += "}\n"
	step(t, s, "large map", prog(`fmt.Sprint(len(large), large[99])`), Patched, "10 [visits] 100n99")
	decls += "\nvar unused = count(\"unused\")\n"
	step(t, s, "adds to what others added to", prog(`"end"`), Restart, "2 [visits unused] end")
	because(t, s, "new global set by init, and it uses main.started, which the program may change: main.unused")
	log := s.Log()
	for _, want := range []string{"patched main.rest, main.word ·", "patched main.rest, main.hits, main.size ·", "patched main.rest, main.conf, main.err, main.frac, +1 more ·", "patched main.rest, main.large ·"} {
		if !strings.Contains(log, want) {
			t.Errorf("hgo did not say %q:\n%s", want, log)
		}
	}
}

// TestInitsCaller checks the names of the source files in code that is loaded
// with such a variable, and in that of its initial value.
func TestInitsCaller(t *testing.T) {
	prog := func(value, decls string) map[string]string {
		return map[string]string{"main.go": serve("\t\"runtime\"", value, "func where() string { _, f, _, _ := runtime.Caller(0); return f }\n"+decls)}
	}
	for name, flags := range map[string][]string{"path": nil, "trimpath": {"-trimpath"}} {
		t.Run(name, func(t *testing.T) {
			s := startFlags(t, prog("where()", ""), flags...)
			file := strings.TrimSpace(s.Body("/"))
			if filepath.IsAbs(file) != (flags == nil) || !strings.HasSuffix(file, "/main.go") {
				t.Fatalf("the file is %q", file)
			}
			step(t, s, "patched", prog(`"v2", where(), at`, "\nvar at = func() string { _, f, _, _ := runtime.Caller(0); return f }()\n"), Patched, "v2 "+file+" "+file)
		})
	}
}

// TestInitsPackages adds such variables to several packages in one save.
func TestInitsPackages(t *testing.T) {
	files := func(lib, use, show string) map[string]string {
		return map[string]string{
			"lib/lib.go": "package lib\n\n" + lib,
			"use/use.go": "package use\n\nimport \"example.com/app/lib\"\n\n" + use,
			"main.go":    serve("\t\"example.com/app/use\"", "visit(), "+show, "var visits int\n\nfunc visit() int { visits++; return visits }"),
		}
	}
	const lib, use = "func Name(n int) string { return names[n] }\n\nvar names = []string{\"a\", \"b\"}\n", "func Get() string { return lib.Name(0) }\n"
	s := startOne(t, files(lib, use, "use.Get()"))
	const lib2 = "\nvar Upper = upper(names)\n\nfunc upper(l []string) (u []string) {\n\tfor _, s := range l {\n\t\tu = append(u, string(s[0]-32))\n\t}\n\treturn u\n}\n"
	const use2 = "\nvar both = lib.Name(1) + lib.Upper[1]\n"
	step(t, s, "one uses the other", files(lib+lib2, strings.Replace(use, "lib.Name(0)", "both", 1)+use2, "use.Get()"), Patched, "2 bB")
	if want := "patched use.Get, lib.Upper, use.both ·"; !strings.Contains(s.Log(), want) {
		t.Errorf("hgo did not say %q:\n%s", want, s.Log())
	}
	step(t, s, "all of it as before", files(lib+lib2, use+use2, "use.Get()"), Patched, "3 a")

	// The code before the save imports a package that nothing needs any more.
	two := files(lib+lib2, use+use2, "use.Get(), old.V")
	two["main.go"] = strings.Replace(two["main.go"], "import (\n", "import (\n\t\"example.com/app/old\"\n", 1)
	two["old/old.go"] = "package old\n\nvar V = 5\n"
	step(t, s, "another import", two, Patched, "4 a 5")
	one := files(lib+lib2, use+use2, "use.Get(), made")
	one["main.go"] += "\nvar made = len(use.Get())\n"
	step(t, s, "a variable instead", one, Patched, "5 a 1")
}

// TestInitsFiles adds one to a package with embedded files, a file for a build
// tag and assembly.
func TestInitsFiles(t *testing.T) {
	asm := map[string]string{
		"amd64": "TEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVQ a+0(FP), AX\n\tADDQ b+8(FP), AX\n\tMOVQ AX, ret+16(FP)\n\tRET\n",
		"arm64": "TEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVD a+0(FP), R0\n\tMOVD b+8(FP), R1\n\tADD R1, R0, R0\n\tMOVD R0, ret+16(FP)\n\tRET\n",
	}[runtime.GOARCH]
	const lib = "package lib\n\nimport \"embed\"\n\n//go:embed *.txt\nvar files embed.FS\n\n//go:embed a.txt\nvar text string\n\nfunc Add(a, b int) int\n\nfunc read(name string) string { b, _ := files.ReadFile(name); return string(b) }\n\nvar made = Add(1, 1)\n\n"
	files := func(get, tagged string) map[string]string {
		return map[string]string{
			"main.go":       serve("\t\"example.com/app/lib\"", "visit(), lib.Get()", "var visits int\n\nfunc visit() int { visits++; return visits }"),
			"lib/lib.go":    lib + get,
			"lib/tag.go":    "//go:build !never\n\npackage lib\n\n" + tagged,
			"lib/never.go":  "//go:build never\n\npackage lib\n\nvar tagged = Add(100, 100)\n",
			"lib/a.txt":     "A",
			"lib/b.txt":     "B",
			"lib/asm.s":     "#include \"textflag.h\"\n\n" + asm,
			"lib/x_test.go": "package lib\n\nvar tested = Add(100, 100)\n",
		}
	}
	s := startOne(t, files("func Get() string { return text }\n", ""))
	step(t, s, "new", files("var b = read(\"b.txt\") + text\n\nfunc Get() string { return b + string(rune(tagged)) }\n", "var tagged = Add(60, made)\n"), Patched, "2 BA>")
}

// TestInitsFlags adds one to a program built with flags that change what its
// code says about the source.
func TestInitsFlags(t *testing.T) {
	prog := func(value, decls string) string {
		return serve("\t\"runtime\"", "visit(), "+value, "var version = \"dev\"\n\nvar visits int\n\nfunc visit() int { visits++; return visits }\n\nfunc where() string { _, f, line, _ := runtime.Caller(1); return fmt.Sprint(f, \":\", line) }\n"+decls)
	}
	before := prog("version", "")
	after := prog("at, length", "\nvar at = where()\n\nvar length = len(twice(version))\n\nfunc twice(s string) string { return s + s }\n")
	line := strings.Count(after[:strings.Index(after, "var at")], "\n") + 1
	t.Run("trimpath", func(t *testing.T) {
		s := startFlags(t, map[string]string{"main.go": before}, "-trimpath")
		step(t, s, "new", map[string]string{"main.go": after}, Patched, fmt.Sprint("2 example.com/app/main.go:", line, " 6"))
	})
	t.Run("overlay", func(t *testing.T) {
		dir, away := t.TempDir(), t.TempDir()
		writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "main.go": "package main\n"})
		main := filepath.Join(dir, "main.go")
		overlay, _ := json.Marshal(map[string]any{"Replace": map[string]string{main: filepath.Join(away, "m.txt")}})
		writeFiles(t, away, map[string]string{"overlay.json": string(overlay), "m.txt": before})
		addr := freeAddr(t)
		s := StartFlags(t, dir, ".", addr, []string{"-overlay", filepath.Join(away, "overlay.json")}, addr)
		s.dir = away
		step(t, s, "new", map[string]string{"m.txt": after}, Patched, fmt.Sprint("2 ", filepath.ToSlash(main), ":", line, " 6"))
	})
	// Then the patch comes with what a debugger wants to know.
	t.Run("debug", func(t *testing.T) {
		s := startFlags(t, map[string]string{"main.go": before}, "-debug", "-v")
		step(t, s, "new", map[string]string{"main.go": after}, Patched, fmt.Sprint("2 ", filepath.ToSlash(filepath.Join(s.dir, "main.go")), ":", line, " 6"))
		step(t, s, "a patch after that", map[string]string{"main.go": strings.Replace(after, "at, length", "length", 1)}, Patched, "3 6")
		if log := s.Log(); strings.Contains(log, "debugger") {
			t.Errorf("hgo has something to say about debuggers:\n%s", log)
		}
	})
	// The program doesn't have the value that the source says.
	t.Run("ldflags", func(t *testing.T) {
		s := startFlags(t, map[string]string{"main.go": before}, "-ldflags", "-X main.version=v1.2.3")
		step(t, s, "new", map[string]string{"main.go": after}, Patched, fmt.Sprint("2 ", filepath.ToSlash(filepath.Join(s.dir, "main.go")), ":", line, " 12"))
	})
}

// TestInitsSignatures adds one together with a changed signature: its code
// calls the new function, and none that would call the old one.
func TestInitsSignatures(t *testing.T) {
	prog := func(value, params, result, args, decls string) map[string]string {
		return map[string]string{"main.go": serve("", "visit(), "+value, "var visits int\n\nfunc visit() int { visits++; return visits }\n\nfunc price("+params+") int { return "+result+" }\n\nfunc total() int { return price("+args+") }\n"+decls)}
	}
	s := startOne(t, prog("total()", "n int", "n", "1", ""))
	step(t, s, "both", prog("total(), sum", "n, tax int", "n + tax", "1, 1", "\nvar sum = total() + price(10, 20)\n"), Patched, "2 2 32")
	step(t, s, "again, and nothing sets it again", prog("total(), sum", "n int", "n", "5", "\nvar sum = total() + price(30)\n"), Restart, "2 5 35")
	because(t, s, "initialization changed: main.init")
}

// TestInitsRestart adds variables whose initial value may not be what it would
// be after a start.
func TestInitsRestart(t *testing.T) {
	for _, tc := range []struct {
		name, imports string
		old, new      string // declarations
		page, reason  string
	}{
		{"uses what the program changes", "", "var names []string\n\nfunc get() any { names = append(names, \"a\"); return len(names) }",
			"var names []string\n\nvar first = len(names)\n\nfunc get() any { names = append(names, \"a\"); return first }", "0",
			"new global set by init, and it uses main.names, which the program may change: main.first"},
		{"uses what the program changed", "", "var names = []string{\"a\"}\n\nfunc set(l []string) { l[0] += \"b\" }\n\nfunc get() any { set(names); return names }",
			"var names = []string{\"a\"}\n\nvar first = names[0]\n\nfunc set(l []string) { l[0] += \"b\" }\n\nfunc get() any { return first }", "a",
			"new global set by init, and it uses main.names, which no longer has the value in the source: main.first"},
		{"registers", "", "var all = map[string]int{}\n\nfunc register(s string) int { all[s] = len(all); return len(all) }\n\nvar a = register(\"a\")\n\nfunc get() any { return all }",
			"var all = map[string]int{}\n\nfunc register(s string) int { all[s] = len(all); return len(all) }\n\nvar a = register(\"a\")\n\nvar b = register(\"b\")\n\nfunc get() any { return all }", "map[a:0 b:1]",
			"new global set by init, and it uses main.all, which the program may change: main.b"},
		{"calls a changed function through one that stays", "", "func one() int { return 1 }\n\nfunc two() int { return one() + 1 }\n\nfunc get() any { return two() }",
			"func one() int { return 10 }\n\nfunc two() int { return one() + 1 }\n\nvar sum = two()\n\nfunc get() any { return sum }", "11",
			"new global set by init, and it uses main.one, which changed in the same save: main.sum"},
		{"uses a value that changes", "", "var limit = 10\n\nfunc get() any { return limit }", "var limit = 20\n\nvar twice = 2 * limit\n\nfunc get() any { return twice }", "40",
			"the initialization of variables in main may have used the old one: main.limit"},
		{"flag", "\t\"flag\"", "func get() any { return flag.NArg() }", "var n = flag.Int(\"n\", 5, \"\")\n\nfunc get() any { return *n }", "5",
			"new global set by init, and it uses flag.Int, but flags are parsed at startup: main.n"},
		{"another variable is computed differently", "", "var a = add(1, 2)\n\nfunc add(a, b int) int { return a + b }\n\nfunc get() any { return a }",
			"var a = add(1, 3)\n\nvar b = add(a, 1)\n\nfunc add(a, b int) int { return a + b }\n\nfunc get() any { return b }", "5",
			"initialization changed: main.init; new global set by init: main.b"},
		{"init function", "", "var a int\n\nfunc get() any { return a }", "var a int\n\nvar b = add(1, 2)\n\nfunc init() { a = b }\n\nfunc add(a, b int) int { return a + b }\n\nfunc get() any { return a }", "3",
			"initialization changed: main.init.0; new global set by init: main.b"},
		{"blank", "", "func add(a, b int) int { return a + b }\n\nfunc get() any { return 1 }",
			"func add(a, b int) int { return a + b }\n\nvar _ = add(1, 2)\n\nvar b = add(2, 3)\n\nfunc get() any { return b }", "5",
			"initialization changed: main.init; new global set by init: main.b"},
		{"local type", "", "func get() any { return 1 }", "var b = func() any { type t struct{ n int }; return t{1} }()\n\nfunc get() any { return b }", "{1}",
			"initialization changed: main.init; new global set by init: main.b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			one := func(decls string) map[string]string {
				return map[string]string{"main.go": serve(tc.imports, "get()", decls)}
			}
			s := startOne(t, one(tc.old))
			step(t, s, tc.name, one(tc.new), Restart, tc.page)
			for _, r := range strings.Split(tc.reason, "; ") {
				because(t, s, r)
			}
		})
	}
}

// TestInitsFail adds a variable whose initial value fails the first time.
func TestInitsFail(t *testing.T) {
	for _, tc := range []struct{ name, does, reason string }{
		{"panics", `panic("boom")`, "new global set by init, which panicked (boom): main.b"},
		{"ends its goroutine", "runtime.Goexit()", "new global set by init, which ended its goroutine: main.b"},
		{"blocks", "select {}", "new global set by init, which took longer than 10s: main.b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			once := filepath.ToSlash(filepath.Join(t.TempDir(), "once"))
			one := func(show, decls string) map[string]string {
				return map[string]string{"main.go": serve("\t\"runtime\"", show, "var _ = runtime.GOOS\n\nvar visits int\n\nfunc visit() int { visits++; return visits }\n"+decls)}
			}
			s := startOne(t, one("visit()", ""))
			step(t, s, tc.name, one("visit(), a, b", `
var a = add(1, 2)

var b = fail()

func add(a, b int) int { return a + b }

func fail() int {
	if os.Mkdir("`+once+`", 0o755) == nil {
		`+tc.does+`
	}
	return 5
}
`), Restart, "2 3 5")
			because(t, s, tc.reason)
		})
	}
}

// In a program of hgo test, a new variable gets its value before the next run.
func TestInitsTests(t *testing.T) {
	prog := func(word, decls, log, testDecls string) map[string]string {
		return map[string]string{"a.go": `package app

import (
	"regexp"
	"strings"
)

var name = strings.ToLower("NONE")

func Setup() { name = "set" }

func Word(s string) string { return ` + word + ` }

func Is(re *regexp.Regexp, s string) bool { return re.MatchString(s) }
` + decls, "a_test.go": `package app

import (
	"os"
	"strings"
	"testing"
)

var runs int

func TestMain(m *testing.M) {
	Setup()
	os.Exit(m.Run())
}

func TestA(t *testing.T) {
	runs++
	t.Log("run", runs, Word("abbc"), strings.ToUpper("x"), ` + log + `)
}
` + testDecls}
	}
	const re, find, want, next = "\nvar re = regexp.MustCompile(`b+`)\n", "re.FindString(s)", "\nvar want = strings.Repeat(\"b\", 3)\n", "\nvar next = runs + 1\n"
	s := startTests(t, prog("s", "", "0", ""), "-v")
	s.run("first run", nil, true, "run 1 abbc X 0")
	s.run("in the package", prog(find, re, "0", ""), true, "patched ", "app.re ·", "run 2 bb X 0", "!restarting")
	s.run("in the tests", prog(find, re, "want", want), true, "patched ", "app.want ·", "run 3 bb X bbb", "!restarting")
	s.run("uses what the tests change", prog(find, re, "want, next", want+next), true,
		"new global set by init, and it uses app.runs, which the program may change: app.next", "run 1 bb X bbb 1")
	s.run("uses what TestMain changes", prog(find, re+"\nvar long = len(name + strings.ToUpper(`b`))\n", "long, next", want+next), true,
		"new global set by init, and it uses app.name, which the program may change: app.long", "run 1 bb X 5 1")
	if code := s.stop(); code != 0 {
		t.Errorf("hgo test exited with %d", code)
	}
}
