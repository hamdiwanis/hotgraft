//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// because checks that hgo gave this reason for its last restart.
func because(t *testing.T, s *Session, reason string) {
	t.Helper()
	log := s.Log()
	i := strings.LastIndex(log, "restarting (state is lost)")
	if i < 0 || !strings.Contains(log[i:], reason) {
		t.Errorf("no restart with the reason %q:\n%s", reason, log[max(i, 0):])
	}
}

// TestValues changes initial values of variables that the program has. A
// counter tells whether it is still the same process.
func TestValues(t *testing.T) {
	prog := func(limit, title, rows, show string) map[string]string {
		return map[string]string{"main.go": serve("", "page()", `
type row struct {
	name string
	n    int
	tags []string
	next *row
	f    func(int) int
	any  any
}

var visits int

var limit = `+limit+`

var title = `+title+`

var rows = []row{`+rows+`}

func double(n int) int { return 2 * n }

func (r row) String() string {
	s := fmt.Sprintf("%v%v%v%v", r.name, r.n, r.tags, r.any)
	if r.f != nil {
		s += fmt.Sprint(" f", r.f(5))
	}
	if r.next != nil {
		s += " " + r.next.String()
	}
	return s
}

func page() string {
	visits++
	return `+show+`
}
`)}
	}
	const show = `fmt.Sprint(visits, " ", limit, " ", title, " ", rows)`
	const a, b = `{name: "a", n: 1, tags: []string{"x"}, f: double}`, `{name: "b", next: &row{name: "c", any: 1.5}, f: func(n int) int { return n + 1 }}`
	// The program answers once before the first step.
	s := startOne(t, prog("10", `"hi"`, a, show))
	step(t, s, "number", prog("20", `"hi"`, a, show), Patched, "2 20 hi [a1[x]<nil> f10]")
	step(t, s, "string", prog("20", `"hello"`, a, show), Patched, "3 20 hello [a1[x]<nil> f10]")
	step(t, s, "another string", prog("20", `"hey"`, a, show), Patched, "4 20 hey [a1[x]<nil> f10]")
	step(t, s, "row", prog("20", `"hey"`, a+", "+b, show), Patched, "5 20 hey [a1[x]<nil> f10 b0[]<nil> f6 c0[]1.5]")
	step(t, s, "function in a row", prog("20", `"hey"`, a+", "+strings.Replace(b, "n + 1", "n + 2", 1), show), Patched, "6 20 hey [a1[x]<nil> f10 b0[]<nil> f7 c0[]1.5]")
	step(t, s, "row put before it", prog("20", `"hey"`, `{name: "z", f: func(int) int { return 0 }}, `+a+", "+b, show), Patched, "7 20 hey [z0[]<nil> f0 a1[x]<nil> f10 b0[]<nil> f6 c0[]1.5]")
	step(t, s, "rows removed", prog("20", `"hey"`, a, show), Patched, "8 20 hey [a1[x]<nil> f10]")
	step(t, s, "with a function", prog("30", `"hey"`, "", `"v2 "+`+show), Patched, "v2 9 30 hey []")
	step(t, s, "back", prog("10", `"hi"`, a, show), Patched, "10 10 hi [a1[x]<nil> f10]")
	step(t, s, "computed", prog("double(5)", `"hi"`, a, show), Patched, "11 10 hi [a1[x]<nil> f10]")
	step(t, s, "computed elements", prog("10", `"hi"`, `{name: "a", n: double(1)}`, show), Restart, "2 10 hi [a2[]<nil>]")
	because(t, s, "initial value changed, and other code has a copy of the old one (field next): main.rows")
	step(t, s, "another type", prog("10.5", `"hi"`, a, show), Restart, "2 10.5 hi [a1[x]<nil> f10]")
	log := s.Log()
	for _, want := range []string{"patched main.limit ·", "patched main.title ·", "patched main.rows ·", "patched main.page, main.limit, main.rows ·"} {
		if !strings.Contains(log, want) {
			t.Errorf("hgo did not say %q", want)
		}
	}
}

// TestValuesRestart changes initial values that can't be set.
func TestValuesRestart(t *testing.T) {
	one := func(show, decls string) map[string]string {
		return map[string]string{"main.go": serve("", show, decls)}
	}
	for _, tc := range []struct {
		name, show, decls string // V is the value
		values            [2]string
		pages             [2]string
		reason            string
	}{
		{"changed by the program", "get()", "var limit = V\n\nfunc get() int { limit++; return limit }", [2]string{"10", "20"}, [2]string{"12", "22"},
			"initial value changed, but the program had changed the variable: main.limit"},
		{"element changed by the program", "get()", "var list = []int{V, 1}\n\nfunc get() int { list[1]++; return list[0] + list[1] }", [2]string{"10", "20"}, [2]string{"13", "23"},
			"initial value changed, but the program had changed the variable: main.list"},
		{"set at startup", "limit", "var limit = V\n\nfunc init() { limit *= 2 }", [2]string{"10", "20"}, [2]string{"20", "40"},
			"initial value changed, and an init function in main may have used the old one: main.limit"},
		{"used by another variable", "double", "var limit = V\n\nvar double = twice()\n\nfunc twice() int { return 2 * limit }", [2]string{"10", "20"}, [2]string{"20", "40"},
			"initial value changed, and the initialization of variables in main may have used the old one: main.limit"},
		{"partly computed", "limits", "var limits = [2]int{V, one()}\n\nfunc one() int { return 1 }", [2]string{"10", "20"}, [2]string{"[10 1]", "[20 1]"},
			""}, // computed again (TestAgain)
		{"pointer to an element", "hold()", "var list = []int{V, 1}\n\nvar held *int\n\nfunc hold() int {\n\tif held == nil {\n\t\theld = &list[0]\n\t}\n\treturn *held\n}", [2]string{"10", "20"}, [2]string{"10", "20"},
			"initial value changed, and code has a pointer to an element: main.list"},
		{"used by a function that startup may call", "sum", "var limit = V\n\nvar sum int\n\nfunc each(f func(int)) { f(1) }\n\nfunc init() { each(func(n int) { sum += n * limit }) }",
			[2]string{"10", "20"}, [2]string{"10", "20"}, "an init function in main may have used the old one: main.limit"},
		{"used by a method that startup may call", "text", "type num int\n\nvar limit = V\n\nfunc (n num) String() string { return fmt.Sprint(limit) }\n\nvar text = fmt.Sprint(num(1))",
			[2]string{"10", "20"}, [2]string{"10", "20"}, "the initialization of variables in main may have used the old one: main.limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startOne(t, one(tc.show, strings.ReplaceAll(tc.decls, "V", tc.values[0])))
			if tc.reason == "" {
				step(t, s, tc.name, one(tc.show, strings.ReplaceAll(tc.decls, "V", tc.values[1])), Patched, tc.pages[1])
				return
			}
			step(t, s, tc.name, one(tc.show, strings.ReplaceAll(tc.decls, "V", tc.values[1])), Restart, tc.pages[1])
			because(t, s, tc.reason)
		})
	}

	// A slice that gets shorter: code that is under way may still go by its
	// old length.
	files := func(names, start, extra string) map[string]string {
		src := serve("\t\"sync/atomic\"\n\t\"time\"", "fmt.Sprint(names, looped.Load())", `
var names = []string{`+names+`}

var looped atomic.Int64

func loop() {
	for i := range names {
		looped.Add(int64(len(names[i])))
		time.Sleep(time.Hour)
	}
}
`+extra)
		return map[string]string{"main.go": strings.Replace(src, "func main() {\n", "func main() {\n\tgo "+start+"\n", 1)}
	}
	for _, tc := range []struct{ name, start, extra, reason string }{
		{"shorter, in a loop that runs", "loop()", "", "initial value changed, but main.loop was using the variable all the time: main.names"},
		{"shorter, with a pointer", "hold()", "\nvar held *[]string\n\nfunc hold() { held = &names }\n", "initial value got shorter, and code has a pointer to it: main.names"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			n := " 1"
			if tc.extra != "" {
				n = " 0"
			}
			s := startOne(t, files(`"a", "b"`, tc.start, tc.extra))
			step(t, s, "longer", files(`"a", "b", "c"`, tc.start, tc.extra), Patched, "[a b c]"+n)
			step(t, s, "shorter", files(`"b"`, tc.start, tc.extra), Restart, "[b]"+n)
			because(t, s, tc.reason)
		})
	}
}

// TestValuesPointer changes an object that code has got a pointer to.
func TestValuesPointer(t *testing.T) {
	prog := func(value string) map[string]string {
		return map[string]string{"main.go": serve("", "page()", `
type conf struct {
	limit int
	names []string
}

var shared = &conf{`+value+`}

var taken *conf

func page() string {
	if taken == nil {
		taken = shared
	}
	return fmt.Sprint(taken.limit, taken.names, " ", shared.limit, shared.names, " ", taken == shared)
}
`)}
	}
	s := startOne(t, prog(`limit: 10, names: []string{"a"}`))
	step(t, s, "number", prog(`limit: 20, names: []string{"a"}`), Patched, "20 [a] 20 [a] true")
	step(t, s, "slice", prog(`limit: 20, names: []string{"a", "b"}`), Patched, "20 [a b] 20 [a b] true")
	step(t, s, "both", prog(`limit: 5, names: []string{"c", "d"}`), Patched, "5 [c d] 5 [c d] true")
	step(t, s, "shorter", prog(`limit: 5, names: []string{"c"}`), Restart, "5 [c] 5 [c] true")
	because(t, s, "initial value got shorter, and code has a pointer to it: main.shared")
}

// TestValuesPackages changes a variable of one package that others use.
func TestValuesPackages(t *testing.T) {
	files := func(lib, use, main string) map[string]string {
		return map[string]string{
			"lib/lib.go": "package lib\n\n" + lib,
			"use/use.go": "package use\n\nimport \"example.com/app/lib\"\n\n" + use,
			"main.go":    serve("\t\"example.com/app/use\"", main, "var visits int\n\nfunc visit() int { visits++; return visits }"),
		}
	}
	const get = "func Get(i int) string { return lib.Names[i] }\n"
	s := startOne(t, files("var Names = []string{\"a\", \"b\"}\n", get, "visit(), use.Get(1)"))
	step(t, s, "value", files("var Names = []string{\"a\", \"B\"}\n", get, "visit(), use.Get(1)"), Patched, "2 B")
	step(t, s, "value and the code that uses it", files("var Names = []string{\"a\", \"B\", \"c\"}\n", get, "visit(), use.Get(2)"), Patched, "3 c")
	step(t, s, "the other way", files("var Names = []string{\"x\"}\n", get, "visit(), use.Get(0)"), Patched, "4 x")
	const first = "\nvar First = lib.Names[0]\n"
	// A new package uses the value as soon as it is there.
	plug := files("var Names = []string{\"y\"}\n", get, "visit(), use.Get(0), plug.First")
	plug["main.go"] = strings.Replace(plug["main.go"], "import (\n", "import (\n\t\"example.com/app/plug\"\n", 1)
	plug["plug/plug.go"] = "package plug\n\nimport \"example.com/app/lib\"\n\nvar First = lib.Names[0]\n"
	step(t, s, "value and a new package that computes something from it", plug, Restart, "2 y y")
	because(t, s, "a new package starts with code that this save changes: example.com/app/lib.Names")
	step(t, s, "without the new package", files("var Names = []string{\"y\"}\n", get, "visit(), use.Get(0)"), Patched, "3 y")
	plug["lib/lib.go"] = "package lib\n\nvar Names = []string{\"y\"}\n\nvar Other = []int{1}\n"
	step(t, s, "a new package", plug, Patched, "4 y y")
	plug["lib/lib.go"] = strings.Replace(plug["lib/lib.go"], "1}", "2}", 1)
	step(t, s, "a value that it did not use", plug, Patched, "5 y y")
	plug["lib/lib.go"] = strings.Replace(plug["lib/lib.go"], "\"y\"", "\"z\"", 1)
	step(t, s, "one that it used", plug, Restart, "2 z z")
	because(t, s, "initial value changed, and the initialization of variables in plug may have used the old one: lib.Names")
	step(t, s, "another package computes something", files("var Names = []string{\"x\"}\n", get+first, "visit(), use.First"), Restart, "2 x")
	step(t, s, "from the value", files("var Names = []string{\"y\"}\n", get+first, "visit(), use.First"), Restart, "2 y")
	because(t, s, "initial value changed, and the initialization of variables in use may have used the old one: lib.Names")

	// A package that is only compiled again, since a function that it calls now
	// keeps a pointer, still has its values.
	const table = "\nvar table = []*int{new(int), &one}\n\nvar one = 1\n\nvar text = \"t\"\n\nfunc Look() string { n := len(table); return text + string(rune(lib.Look(&n))) }\n"
	step(t, s, "a function that looks at a variable", files("var kept *int\n\nfunc Look(n *int) int { return '0' + *n }\n", table, "visit(), use.Look()"), Restart, "2 t2")
	step(t, s, "and now keeps it", files("var kept *int\n\nfunc Look(n *int) int { kept = n; return 'a' + *n }\n", table, "visit(), use.Look()"), Patched, "3 tc")
	if log := s.Log(); !strings.Contains(log, "patched lib.Look, use.Look ·") {
		t.Errorf("hgo did not patch the two functions alone:\n%s", log)
	}
}

// TestValuesOldCode changes a value and, in the same save, code that gets no
// jump from the old version to the new one. What still runs of that must not
// see a value that it was not made for.
func TestValuesOldCode(t *testing.T) {
	const names3, names1 = "var names = []string{\"a\", \"b\", \"c\"}\n", "var names = []string{\"x\"}\n"
	const pick2, pick0 = "func pick(i int) string { return names[i] }\n", "func pick(i int, more string) string { return names[i] + more }\n"
	const keep = "type job struct{ n int }\n\nvar queue []*job\n\n"
	const looks, keeps = keep + "var limit = 10\n\nfunc handle(j *job) int { return j.n + limit }\n", keep + "var limit = 20\n\nfunc handle(j *job) int { queue = append(queue, j); return j.n + limit }\n"
	const page = "func page() int { var j job; j.n = 1; return handle(&j) }\n"
	loop := func(call string) string {
		return "func loop() { for { " + call + "; time.Sleep(time.Hour) } }\n"
	}
	for _, tc := range []struct {
		name          string
		before, after [2]string // the page's value and the declarations
		verdict       Verdict
		page, says    string
	}{
		{"signature", [2]string{"pick(2)", names3 + pick2}, [2]string{"pick(0, \"y\")", names1 + pick0},
			Patched, "xy", "main.pick, main.names ·"},
		{"signature, and a caller runs", [2]string{"pick(2)", names3 + pick2 + loop("pick(1)")}, [2]string{"pick(0, \"y\")", names1 + pick0 + loop("pick(0, \"\")")},
			Restart, "xy", "signature changed: main.pick, called by main.loop, which is still running"},
		{"kept pointer", [2]string{"page()", looks + page}, [2]string{"page()", keeps + page},
			Patched, "21", "patched main.handle, main.page, main.limit ·"},
		{"kept pointer, and a caller runs", [2]string{"page()", looks + page + loop("var j job; handle(&j)")}, [2]string{"page()", keeps + page + loop("var j job; handle(&j)")},
			Restart, "21", "main.handle now keeps j, which can be on the stack of main.loop, which is still running"},
		{"removed function", [2]string{"last()", names3 + "func last() string { return names[2] }\n"}, [2]string{"names[0]", names1},
			Restart, "x", "initial value got shorter, and code that is no longer in the source may still use it: main.names"},
		{"removed function, longer", [2]string{"last()", names1 + "func last() string { return names[0] }\n"}, [2]string{"names[2]", names3},
			Patched, "c", "main.names ·"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			prog := func(src [2]string) map[string]string {
				if !strings.Contains(src[1], "func loop()") {
					return map[string]string{"main.go": serve("", src[0], src[1])}
				}
				return map[string]string{"main.go": strings.Replace(serve("\t\"time\"", src[0], src[1]), "func main() {\n", "func main() {\n\tgo loop()\n", 1)}
			}
			s := startOne(t, prog(tc.before))
			step(t, s, "change", prog(tc.after), tc.verdict, tc.page)
			if !strings.Contains(s.Log(), tc.says) {
				t.Errorf("hgo did not say %q:\n%s", tc.says, s.Log())
			}
		})
	}
}

// TestValuesLinked changes the initial value of a variable that has another one
// from -ldflags -X: that stays.
func TestValuesLinked(t *testing.T) {
	prog := func(version, limit string) map[string]string {
		return map[string]string{"main.go": serve("", "version, limit", "var version = "+version+"\n\nvar limit = "+limit+"\n")}
	}
	s := startFlags(t, prog(`"dev"`, "1"), "-ldflags", "-X main.version=one")
	step(t, s, "both", prog(`"none"`, "2"), Patched, "one 2")
	if log := s.Log(); !strings.Contains(log, "patched main.limit ·") {
		t.Errorf("hgo did not say that only main.limit was set:\n%s", log)
	}
}

// TestValuesDebug sets one in a program that hgo made for a debugger: the patch
// brings data and no code, and there is nothing to tell the debugger.
func TestValuesDebug(t *testing.T) {
	prog := func(value, limit string) map[string]string {
		return map[string]string{"main.go": serve("", value, "var limit = "+limit+"\n")}
	}
	s := startFlags(t, prog("limit", "1"), "-debug", "-v")
	step(t, s, "variable", prog("limit", "2"), Patched, "2")
	step(t, s, "both", prog(`"limit", limit`, "3"), Patched, "limit 3")
	step(t, s, "variable again", prog(`"limit", limit`, "4"), Patched, "limit 4")
	if log := s.Log(); strings.Contains(log, "debugger") {
		t.Errorf("hgo has something to say about debuggers:\n%s", log)
	}
}
