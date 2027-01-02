//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"
)

// againProg is a server with the package-level declarations decls, whose page
// starts with the number of visits. The expression show is the rest of it.
func againProg(imports, decls, show string) map[string]string {
	for i, imp := range strings.Fields(imports) {
		if i == 0 {
			imports = ""
		}
		imports += "\t\"" + imp + "\"\n"
	}
	return map[string]string{"use/use.go": "package use\n\nfunc Call(f func(string) string, s string) string { return f(s) }\n\nvar Kept func(string) string\n\nfunc Keep(f func(string) string) { Kept = f }\n", "main.go": serve(strings.TrimSuffix(imports, "\n"), "page()", `
var visits int

func page() string {
	visits++
	return fmt.Sprint(visits, " ", show())
}

func show() string { return `+show+` }

`+decls+"\n")}
}

// rows returns n rows of a map literal.
func rows(key string, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "`%s%d`: `%d`, ", key, i, i)
	}
	return b.String()
}

// TestAgain changes computed initial values of variables that the program has.
func TestAgain(t *testing.T) {
	for _, tc := range []struct{ name, imports, decls, show, old, new, before, after string }{
		{"regexp", "regexp", "var word = regexp.MustCompile(`[a-z]+`)", `word.FindString("abc 12")`, "[a-z]", "[0-9]", "abc", "12"},
		{"replacer", "strings", "var r = strings.NewReplacer(`a`, `b`)", `r.Replace("aaa")`, "`b`", "`c`", "bbb", "ccc"},
		{"template", "strings text/template", "var tmpl = template.Must(template.New(`x`).Parse(`hello {{.}}`))\n\nfunc render(s string) string {\n\tvar b strings.Builder\n\tif err := tmpl.Execute(&b, s); err != nil {\n\t\treturn err.Error()\n\t}\n\treturn b.String()\n}", `render("you")`, "hello {{.}}", "bye {{.}}!", "hello you", "bye you!"},
		{"html template", "strings html/template", "var tmpl = template.Must(template.New(`x`).Parse(`hello {{.}}`))\n\nfunc render(s string) string {\n\tvar b strings.Builder\n\tif err := tmpl.Execute(&b, s); err != nil {\n\t\treturn err.Error()\n\t}\n\treturn b.String()\n}", `render("<")`, "hello {{.}}", "bye {{.}}!", "hello &lt;", "bye &lt;!"},
		{"string", "strings", "var title = strings.ToUpper(`one`)", `title + fmt.Sprint(len(title))`, "`one`", "`seven`", "ONE3", "SEVEN5"},
		{"shorter string", "strings", "var title = strings.ToUpper(`seven`)", `title + fmt.Sprint(len(title))`, "`seven`", "`one`", "SEVEN5", "ONE3"},
		{"number", "strings", "var n = len(strings.Fields(`a b`))", `fmt.Sprint(n)`, "a b", "a b c", "2", "3"},
		{"map", "strings", "var engines = map[string]string{\n\t`a`: strings.ToUpper(`x`),\n\t`b`: `two`,\n}", `engines["a"] + engines["b"] + fmt.Sprint(len(engines))`, "`two`,", "`2`,\n\t`c`: `three`,", "Xtwo2", "X23"},
		{"large maps", "", "var a = map[string]string{" + rows("a", 30) + "}\n\nvar b = map[string]string{" + rows("b", 40) + "`x`: `1`}\n\nvar c = map[string]string{" + rows("c", 50) + "}", `fmt.Sprint(len(a), a["a7"], len(b), b["x"], len(c), c["c9"])`, "`x`: `1`", "`x`: `2`, `y`: `3`", "307411509", "307422509"},
		{"rows with pointers to variables", "slices", "type kind struct{ name string }\n\nvar one, two = kind{`one`}, kind{`two`}\n\ntype step struct{ stmts []string; kind *kind }\n\nvar steps = []step{{slices.Concat([]string{`a`}, []string{`b`}), &one}}\n\ntype conn struct{ kind *kind }\n\nfunc use(c conn) (l []step) {\n\tfor _, s := range steps {\n\t\tif s.kind == c.kind {\n\t\t\tl = append(l, s)\n\t\t}\n\t}\n\treturn l\n}", `fmt.Sprint(len(use(conn{&one})), len(use(conn{&two})))`, "&one}}", "&one}, {nil, &two}}", "1 0", "1 1"},
		{"map of sets", "", "var reserved = map[string]struct{}{`con`: {}, `nul`: {}}\n\nfunc is(s string) bool { _, ok := reserved[s]; return ok }", `fmt.Sprint(is("con"), is("aux"))`, "`nul`: {}", "`nul`: {}, `aux`: {}", "true false", "true true"},
		{"table of functions", "strings", "var gens = map[string]func(string) string{\n\t`up`: strings.ToUpper,\n\t`pre`: prefix(`<`),\n}\n\nfunc prefix(p string) func(string) string { return func(s string) string { return p + s } }", `gens["up"]("a") + gens["pre"]("b")`, "prefix(`<`),", "prefix(`>`),\n\t`low`: strings.ToLower,", "A<b", "A>b"},
		{"config", "path/filepath", "type config struct{ Path string; Limit int }\n\nfunc (c *config) text() string { return fmt.Sprint(c.Path, c.Limit) }\n\nvar conf = &config{Path: filepath.ToSlash(filepath.Join(`a`, `b`)), Limit: 1}", `conf.text()`, "`b`)), Limit: 1", "`c`)), Limit: 2", "a/b1", "a/c2"},
		{"list of structs", "slices", "type step struct{ name string; stmts []string }\n\nvar steps = []step{{`one`, slices.Concat([]string{`a`}, []string{`b`})}, {`two`, nil}}", `fmt.Sprint(steps)`, "{`two`, nil}", "{`two`, nil}, {`three`, []string{`c`}}", "[{one [a b]} {two []}]", "[{one [a b]} {two []} {three [c]}]"},
		{"laid out before", "strings", "var _ = strings.ToUpper\n\nvar title = `one`", `title`, "= `one`", "= strings.ToUpper(`two`)", "one", "TWO"},
		{"laid out now", "strings", "var _ = strings.ToUpper\n\nvar title = strings.ToUpper(`two`)", `title`, "= strings.ToUpper(`two`)", "= `one`", "TWO", "one"},
		{"read by others", "strings", "var base = `v1`\n\nvar api = `/` + strings.ToLower(base)\n\nvar full = len(api) + 1", `fmt.Sprint(base, api, full)`, "`v1`", "`v200`", "v1/v14", "v200/v2006"},
		{"computed from it", "regexp", "var num = `[0-9]`\n\nvar nums = regexp.MustCompile(num + `+`)\n\nvar all = regexp.MustCompile(`^` + nums.String() + `$`)", `fmt.Sprint(nums, all.MatchString("12"), all.MatchString("aa"))`, "[0-9]", "[a-z]", "[0-9]+ true false", "[a-z]+ false true"},
		{"own functions", "", "var squares = table(3)\n\nfunc table(n int) (l []int) {\n\tfor i := range n {\n\t\tl = append(l, i*i)\n\t}\n\treturn l\n}", `fmt.Sprint(squares)`, "table(3)", "table(5)", "[0 1 4]", "[0 1 4 9 16]"},
		{"used by a goroutine that waits", "strings", "type conf struct{ name string; tags map[string]string }\n\nfunc newConf(s string) *conf { return &conf{strings.ToUpper(s), map[string]string{s: s}} }\n\nvar c = newConf(`a`)\n\nfunc (c *conf) text() string { return fmt.Sprint(c.name, ` `, c.tags) }\n\nvar asked, answers chan string\n\nfunc now() string { return c.text() }\n\nfunc work() {\n\tfor range asked {\n\t\tanswers <- now()\n\t}\n}\n\nfunc ask() string {\n\tif asked == nil {\n\t\tasked, answers = make(chan string), make(chan string)\n\t\tgo work()\n\t}\n\tasked <- ``\n\treturn <-answers\n}", `ask()`, "newConf(`a`)", "newConf(`b`)", "A map[a:a]", "B map[b:b]"},
		{"strings that others copied", "strings", "type conf struct{ name string; tags map[string]string }\n\nvar c = &conf{strings.ToUpper(`the first name`), map[string]string{`a`: strings.ToUpper(`the first tag`)}}\n\nvar names []string\n\nfunc use() string { names = append(names, c.name, c.tags[`a`]); return c.name + c.tags[`a`] }", `use()`, "the first tag", "the second tag", "THE FIRST NAMETHE FIRST TAG", "THE FIRST NAMETHE SECOND TAG"},
		{"several of one call", "strings", "var pre, _, found = strings.Cut(`a=b`, `=`)", `fmt.Sprint(pre, found)`, "a=b", "ab", "atrue", "abfalse"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := startFlags(t, againProg(tc.imports, tc.decls, tc.show), "-v")
			if got := s.Body("/"); got != "2 "+tc.before+"\n" {
				t.Fatalf("the page is %q", got)
			}
			decls := strings.Replace(tc.decls, tc.old, tc.new, 1)
			if decls == tc.decls {
				t.Fatal("no change")
			}
			step(t, s, "changed", againProg(tc.imports, decls, tc.show), Patched, "3 "+tc.after)
			// And once more, from what the patch set.
			step(t, s, "back", againProg(tc.imports, tc.decls, tc.show), Patched, "4 "+tc.before)
			step(t, s, "with new code", againProg(tc.imports, decls, "`new ` + "+tc.show), Patched, "5 new "+tc.after)
		})
	}
}

// TestAgainErrors changes the text of errors that the program has.
func TestAgainErrors(t *testing.T) {
	prog := func(text, show string) map[string]string {
		return againProg("errors", `
var errGone = errors.New(name("`+text+`"))

var errFull = fmt.Errorf("`+text+`: %w", errors.ErrUnsupported)

func name(s string) string { return fmt.Sprint(s) }

// last is an error from before.
var last error

func fail() error {
	if last == nil {
		last = errGone
	}
	return last
}
`, show)
	}
	const show = `fmt.Sprint(fail(), " ", errors.Is(fail(), errGone), last == errGone, errFull, errors.Is(errFull, errors.ErrUnsupported))`
	s := startOne(t, prog("gone", show))
	if got := s.Body("/"); got != "2 gone true true gone: unsupported operation true\n" {
		t.Fatalf("the page is %q", got)
	}
	step(t, s, "text", prog("it is gone", show), Patched, "3 it is gone true true it is gone: unsupported operation true")
	step(t, s, "shorter", prog("no", show), Patched, "4 no true true no: unsupported operation true")
}

// TestAgainRestarts changes initial values that may not be computed again.
func TestAgainRestarts(t *testing.T) {
	for _, tc := range []struct{ name, imports, decls, show, old, new, after, reason string }{
		{"assigned", "strings", "var title = strings.ToUpper(`one`)\n\nfunc set() { title = `x` }", `title`, "`one`", "`two`", "TWO", "initial value changed, and the program may have changed it since: main.title"},
		{"element assigned", "strings", "var m = map[string]string{`a`: strings.ToUpper(`x`)}\n\nfunc set() { m[`b`] = `c` }", `fmt.Sprint(m)`, "`x`", "`y`", "map[a:Y]", "initial value changed, and the program may have changed it since: main.m"},
		{"pointer", "strings", "var title = strings.ToUpper(`one`)\n\nvar p *string\n\nfunc set() { p = &title }", `title`, "`one`", "`two`", "TWO", "initial value changed, and the program may have changed it since: main.title"},
		{"field of what it points to", "strings", "type conf struct{ name string }\n\nvar c = &conf{strings.ToUpper(`x`)}\n\nfunc (c *conf) set() { c.name = `z` }", `c.name`, "`x`", "`y`", "Y", "initial value changed, and the program may have changed it since: main.c"},
		{"held elsewhere", "regexp", "var re = regexp.MustCompile(`a`)\n\ntype user struct{ re *regexp.Regexp }\n\nvar u *user\n\nfunc use() string {\n\tif u == nil {\n\t\tu = &user{re}\n\t}\n\treturn u.re.String()\n}", `use()`, "`a`", "`b`", "b", "initial value changed, and other code has a copy of the old one: main.re"},
		{"method value held elsewhere", "regexp", "var re = regexp.MustCompile(`a`)\n\nvar match func(string) bool\n\nfunc use(s string) bool {\n\tif match == nil {\n\t\tmatch = re.MatchString\n\t}\n\treturn match(s)\n}", `fmt.Sprint(use("b"))`, "`a`", "`b`", "true", "initial value changed, and other code has a copy of the old one: main.re"},
		{"rows with pointers that it made", "", "type kind struct{ name string }\n\ntype step struct{ kind *kind }\n\nfunc ptr[T any](v T) *T { return &v }\n\nvar steps = []step{{ptr(kind{`a`})}}\n\nvar last *kind", `func() string { if last == nil { last = steps[0].kind }; return last.name }()`, "kind{`a`}", "kind{`b`}", "b", "initial value changed, and other code has a copy of the old one (field kind): main.steps"},
		{"kept by another package", "example.com/app/use", "var f = prefix(`<`)\n\nfunc prefix(p string) func(string) string { return func(s string) string { return p + s } }\n\nfunc call() string {\n\tif use.Kept == nil {\n\t\tuse.Keep(f)\n\t}\n\treturn use.Kept(`a`)\n}", `call()`, "prefix(`<`)", "prefix(`>`)", ">a", "initial value changed, and other code has a copy of the old one: main.f"},
		{"a method keeps it", "strings", "type conf struct{ name string }\n\nvar c = &conf{strings.ToUpper(`x`)}\n\nvar get func() string\n\nfunc (c *conf) getter() func() string { return func() string { return c.name } }\n\nfunc use() string {\n\tif get == nil {\n\t\tget = c.getter()\n\t}\n\treturn get()\n}", `use()`, "`x`", "`y`", "Y", "initial value changed, and other code has a copy of the old one: main.c"},
		{"cache", "sync", "type cache struct {\n\tmu sync.Mutex\n\tm  map[string]int\n}\n\nfunc newCache(n int) *cache { return &cache{m: make(map[string]int, n)} }\n\nvar c = newCache(1)\n\nfunc (c *cache) hit() int { c.mu.Lock(); defer c.mu.Unlock(); c.m[`a`]++; return c.m[`a`] }", `fmt.Sprint(c.hit())`, "newCache(1)", "newCache(2)", "2", "initial value changed, and the program may have changed it since: main.c"},
		{"sync.Map", "sync", "var m = newMap(1)\n\nfunc newMap(n int) *sync.Map { m := &sync.Map{}; m.Store(1, n); return m }", `fmt.Sprint(m.Load(1))`, "newMap(1)", "newMap(2)", "2 true", "initial value changed, and computing the old one used sync.(*Map).Store, which may have left something behind: main.m"},
		{"function with a state", "", "var next = counter(1)\n\nfunc counter(n int) func() int { return func() int { n++; return n } }", `fmt.Sprint(next())`, "counter(1)", "counter(5)", "7", "initial value changed, and the old one has a function that may have state, main.counter.func1: main.next"},
		{"used by an init function", "strings", "var title = strings.ToUpper(`one`)\n\nvar first string\n\nfunc init() { first = title[:2] }", `first`, "`one`", "`two`", "TW", "initial value changed, and an init function in main may have used the old one: main.title"},
		{"used by a function that init calls", "strings", "var title = strings.ToUpper(`one`)\n\nvar first string\n\nfunc init() { start() }\n\nfunc start() { first = title[:2] }", `first`, "`one`", "`two`", "TW", "initial value changed, and an init function in main may have used the old one: main.title"},
		{"another name for an error of a library", "errors io", "var errDone = io.EOF\n\nvar _ = errors.New", `fmt.Sprint(io.EOF, errDone)`, "errDone = io.EOF", "errDone = errors.New(`done`)", "EOF done", "initial value changed, and code may compare errors with the old one: main.errDone"},
		{"another name for an error", "errors", "var errFull = errors.New(`full`)\n\nvar errBusy = pick(1)\n\nfunc pick(n int) error { if n == 1 { return errFull }; return fmt.Errorf(`busy`) }", `fmt.Sprint(errFull, errBusy)`, "pick(1)", "pick(2)", "full busy", "initial value changed, and code may compare errors with the old one: main.errBusy"},
		{"goroutine", "strings time", "type conf struct{ name string }\n\nfunc newConf(s string) *conf { return &conf{strings.ToUpper(s)} }\n\nvar c = newConf(`a`)\n\nvar last string\n\nfunc (c *conf) loop() { for { last = c.name; time.Sleep(time.Millisecond) } }\n\nfunc use() string {\n\tif last == `` {\n\t\tgo c.loop()\n\t}\n\ttime.Sleep(50 * time.Millisecond)\n\treturn last\n}", `use()`, "newConf(`a`)", "newConf(`b`)", "B", "initial value changed, and a goroutine was started with the old one: main.c"},
		{"method of an embedded map", "", "type hits map[string]int\n\nfunc (h hits) add(k string) int { h[k]++; return h[k] }\n\ntype conf struct{ hits; name string }\n\nfunc newConf(s string) *conf { return &conf{hits{}, s} }\n\nvar c = newConf(`a`)", `fmt.Sprint(c.name, " ", c.add("x"))`, "newConf(`a`)", "newConf(`b`)", "b 2", "initial value changed, and the program may have changed it since: main.c"},
		{"assigned by a generic function", "", "type conf struct{ name string }\n\nfunc newConf(s string) *conf { return &conf{s + `!`} }\n\nvar c = newConf(`a`)\n\nfunc set[T any](p *T, v T) { *p = v }\n\nfunc (x *conf) reset() string { s := x.name; set(x, conf{}); return s }", `c.reset()`, "newConf(`a`)", "newConf(`b`)", "", "initial value changed, and the program may have changed it since: main.c"},
		{"called a function that counts", "", "func counter() func() int { n := 0; return func() int { n++; return n } }\n\nvar next = counter()\n\nvar id = next()", `fmt.Sprint(id, next())`, "id = next()", "id = 5", "5 2", "initial value changed, and computing the old one used main.counter.func1, which may have left something behind: main.id"},
		{"registers", "", "var names []string\n\nvar id = register(`a`)\n\nfunc register(n string) int { names = append(names, n); return len(names) }", `fmt.Sprint(id, names)`, "`a`", "`b`", "1 [b]", "main.id"},
		{"starts a goroutine", "", "var c = start(1)\n\nfunc start(n int) chan int { c := make(chan int); go func() { for { c <- n } }(); return c }", `fmt.Sprint(<-c)`, "start(1)", "start(2)", "2", "main.c"},
		{"started a goroutine", "sync/atomic time", "var n atomic.Int64\n\nvar id = start(1)\n\nfunc start(d int64) int { go func() { for { n.Store(d); time.Sleep(time.Millisecond) } }(); return int(d) }", `fmt.Sprint(id)`, "start(1)", "start(2)", "2", "main.id"},
		{"can hold anything", "strings", "var m = map[string]any{`a`: strings.ToUpper(`x`)}", `fmt.Sprint(m)`, "`x`", "`y`", "map[a:Y]", "initial value changed, and it can hold anything: main.m"},
		{"reads a file", "", "var home = read(`/none1`)\n\nfunc read(f string) string { _, err := os.ReadFile(f); return fmt.Sprint(f, err != nil) }", `home`, "none1", "none2", "/none2true", "initial value changed, and computing the old one used os.ReadFile, which may have left something behind: main.home"},
		{"panics", "strings", "var n = one(`x`)\n\nfunc one(s string) string { if s == `p` && visits > 0 { panic(s) }; return strings.ToUpper(s) }", `n`, "`x`", "`p`", "P", "main.n"},
		{"error that another has", "errors", "var errA = errors.New(fmt.Sprint(`a`))\n\nvar all = []error{errA}", `fmt.Sprint(errA, all[0] == errA)`, "`a`", "`b`", "b true", "main.errA"},
		{"other type of error", "errors", "var errA = errors.New(fmt.Sprint(`a`))\n\nvar _ = errors.New", `fmt.Sprint(errA)`, "errors.New(fmt.Sprint(`a`))", "fmt.Errorf(`b %w`, errors.ErrUnsupported)", "b unsupported operation", "initial value changed, and code may compare errors with the old one: main.errA"},
		{"read by one that registers", "", "var base = 1\n\nvar names []string\n\nvar id = register(base)\n\nfunc register(n int) int { names = append(names, fmt.Sprint(n)); return n }", `fmt.Sprint(id, names)`, "base = 1", "base = 2", "2 [2]", "initial value is computed from main.base, which changed, and "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startOne(t, againProg(tc.imports, tc.decls, tc.show))
			s.Body("/")
			decls := strings.Replace(tc.decls, tc.old, tc.new, 1)
			if decls == tc.decls {
				t.Fatal("no change")
			}
			step(t, s, "changed", againProg(tc.imports, decls, tc.show), Restart, "2 "+tc.after)
			because(t, s, tc.reason)
		})
	}
}

// TestAgainHeld changes initial values that something else has, or a part of
// them, in ways that only show in the memory of the program.
func TestAgainHeld(t *testing.T) {
	const conf = "type conf struct{ name string; tags map[string]string }\n\nfunc newConf(s string) *conf { return &conf{strings.ToUpper(s), map[string]string{`k`: s}} }\n\n"
	const has = " still has something of the old one: main."
	for _, tc := range []struct{ name, imports, decls, show, old, new, after, reason string }{
		{"in a closure of a loop", "regexp", "type route struct{ path string; re *regexp.Regexp }\n\nvar routes = []route{{`/a`, regexp.MustCompile(`a`)}}\n\nvar mux = map[string]func() string{}\n\nfunc use() string {\n\tif len(mux) == 0 {\n\t\tfor _, r := range routes {\n\t\t\tmux[r.path] = func() string { return r.re.String() }\n\t\t}\n\t}\n\treturn mux[`/a`]()\n}", `use()`, "MustCompile(`a`)", "MustCompile(`b`)", "b", has + "routes"},
		{"an element of a map", "", "type plan struct{ limits map[string]int }\n\nfunc newPlan(n int) plan { return plan{map[string]int{`n`: n}} }\n\nvar plans = map[string]plan{`free`: newPlan(1)}\n\ntype user struct{ plan plan }\n\nvar u *user\n\nfunc login() *user {\n\tif u == nil {\n\t\tu = &user{plans[`free`]}\n\t}\n\treturn u\n}", `fmt.Sprint(login().plan.limits["n"])`, "newPlan(1)", "newPlan(2)", "2", has + "plans"},
		{"a copy of what it points to", "strings", conf + "var c = newConf(`a`)\n\nvar snap conf\n\nfunc use() string {\n\tif snap.tags == nil {\n\t\tsnap = *c\n\t}\n\treturn snap.tags[`k`]\n}", `use()`, "newConf(`a`)", "newConf(`b`)", "b", "initial value changed, and main.snap" + has + "c"},
		{"a copy that a method returned", "strings", conf + "var c = newConf(`a`)\n\nfunc (c *conf) get() conf { return *c }\n\nvar all []conf\n\nfunc use() string {\n\tif all == nil {\n\t\tall = append(all, c.get())\n\t}\n\treturn all[0].tags[`k`]\n}", `use()`, "newConf(`a`)", "newConf(`b`)", "b", has + "c"},
		{"a function in a copy", "", "type op struct{ name string; f func() string }\n\nfunc newOp(s string) op { return op{s, func() string { return s + `!` }} }\n\nvar o = newOp(`a`)\n\nvar last op\n\nfunc use() string {\n\tif last.f == nil {\n\t\tlast = o\n\t}\n\treturn last.f()\n}", `use()`, "newOp(`a`)", "newOp(`b`)", "b!", "initial value changed, and main.last" + has + "o"},
		{"an iterator", "iter maps slices strings", "var tags = map[string]string{`a`: strings.ToUpper(`x`)}\n\nvar names iter.Seq[string]\n\nfunc list(s iter.Seq[string]) iter.Seq[string] { return s }\n\nfunc use() string {\n\tif names == nil {\n\t\tfor range 1 {\n\t\t\tnames = list(maps.Keys(tags))\n\t\t}\n\t}\n\treturn fmt.Sprint(slices.Sorted(names))\n}", `use()`, "{`a`:", "{`b`: ``, `a`:", "[a b]", "initial value changed, and other code has a copy of the old one: main.tags"},
		{"a method that fmt calls keeps it", "strings", conf + "var c = newConf(`a`)\n\nvar last *conf\n\nfunc (x *conf) String() string {\n\tif last == nil {\n\t\tlast = x\n\t}\n\treturn last.name\n}", `fmt.Sprint(c)`, "newConf(`a`)", "newConf(`b`)", "B", "initial value changed, and main.last" + has + "c"},
		{"a goroutine in a closure", "strings time", conf + "var c = newConf(`a`)\n\nfunc (c *conf) loop() { for { last = c.name; time.Sleep(time.Millisecond) } }\n\nvar last string\n\nfunc start() { go func() { run(); _ = 1 }() }\n\nfunc run() { c.loop() }\n\nfunc use() string {\n\tif last == `` {\n\t\tstart()\n\t}\n\ttime.Sleep(50 * time.Millisecond)\n\treturn last\n}", `use()`, "newConf(`a`)", "newConf(`b`)", "B", "main.c"},
		{"a goroutine in a function", "time", "func newLoop(s string) func() { return func() { for { last = s; time.Sleep(time.Millisecond) } } }\n\nvar loop = newLoop(`a`)\n\nvar last string\n\nfunc start() { go func() { loop() }() }\n\nfunc use() string {\n\tif last == `` {\n\t\tstart()\n\t}\n\ttime.Sleep(50 * time.Millisecond)\n\treturn last\n}", `use()`, "newLoop(`a`)", "newLoop(`b`)", "b", "a goroutine in main.newLoop.func1" + has + "loop"},
		{"numbers in the program's image", "strings", "type plan struct{ name string; days []int }\n\nvar plans = []plan{{strings.ToUpper(`free`), []int{1, 2}}}\n\ntype user struct{ plan plan }\n\nvar cur *user\n\nfunc use() *user {\n\tif cur == nil {\n\t\tfor _, x := range plans {\n\t\t\tcur = &user{plan: x}\n\t\t}\n\t}\n\treturn cur\n}", `fmt.Sprint(use().plan.days)`, "{1, 2}", "{1, 2, 3}", "[1 2 3]", has + "plans"},
		{"a part of another variable", "strings", "var all = [3]string{strings.ToUpper(`a`), `b`, `c`}\n\nvar top = all[:2]", `fmt.Sprint(all, top)`, "(`a`)", "(`z`)", "[Z b c] [Z b]", "initial value changed, and something that was computed with it has a pointer to the variable itself: main.all"},
		{"a part of an array of numbers", "crypto/sha256", "var key = sha256.Sum256([]byte(`a`))\n\nvar short = key[:2]", `fmt.Sprint(short)`, "(`a`)", "(`b`)", "[62 35]", "initial value changed, and something that was computed with it has a pointer to the variable itself: main.key"},
		{"in the program's image", "strings", "type conf struct{ name string }\n\nvar c = &conf{name: strings.ToUpper(`a`)}\n\nvar held []*conf\n\nfunc (c *conf) each(f func(*conf)) { f(c) }\n\nfunc use() string {\n\tif held == nil {\n\t\tc.each(func(c *conf) { held = append(held, c) })\n\t}\n\treturn held[0].name\n}", `use()`, "ToUpper(`a`)", "ToUpper(`b`)", "B", "main.c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startOne(t, againProg(tc.imports, tc.decls, tc.show))
			s.Body("/")
			decls := strings.Replace(tc.decls, tc.old, tc.new, 1)
			if decls == tc.decls {
				t.Fatal("no change")
			}
			step(t, s, "changed", againProg(tc.imports, decls, tc.show), Restart, "2 "+tc.after)
			because(t, s, tc.reason)
		})
	}
}

// TestAgainOther removes, moves and reorders variables with computed values.
func TestAgainOther(t *testing.T) {
	const (
		a = "var a = regexp.MustCompile(`a`)\n\n"
		b = "var b = regexp.MustCompile(`b`)\n\n"
		c = "var c = register(`c`)\n\n"
		d = "var d = register(`d`)\n\n"
		f = "var names []string\n\nfunc register(n string) int { names = append(names, n); return len(names) }\n\n"
	)
	prog := func(show string, decls ...string) map[string]string {
		return againProg("regexp", "var _ *regexp.Regexp\n\n"+f+strings.Join(decls, ""), show)
	}
	s := startOne(t, prog("fmt.Sprint(a, b, c, d, names)", a, b, c, d))
	if got := s.Body("/"); got != "2 a b 1 2 [c d]\n" {
		t.Fatalf("the page is %q", got)
	}
	step(t, s, "another order", prog("fmt.Sprint(a, b, c, d, names)", b, c, a, d), NoChange, "3 a b 1 2 [c d]")
	files := prog("fmt.Sprint(a, b, c, d, names)", b, c, d)
	files["more.go"] = "package main\n\nimport \"regexp\"\n\n" + a
	step(t, s, "another file", files, NoChange, "4 a b 1 2 [c d]")
	files = prog("fmt.Sprint(b, c, d, names)", b, c, d)
	files["more.go"] = "package main\n"
	step(t, s, "removed", files, Patched, "5 b 1 2 [c d]")
	step(t, s, "back, with another value", prog("fmt.Sprint(a, b, c, d, names)", strings.Replace(a, "`a`", "`z`", 1), b, c, d), Patched, "6 z b 1 2 [c d]")
	step(t, s, "another order of calls that do something", prog("fmt.Sprint(a, b, c, d, names)", a, b, d, c), Restart, "2 a b 2 1 [d c]")
	step(t, s, "one that did something removed", prog("fmt.Sprint(a, b, c, names)", a, b, c), Restart, "2 a b 1 [c]")
}

// TestAgainPackages changes a computed value that another package uses.
func TestAgainPackages(t *testing.T) {
	prog := func(pattern, use string) map[string]string {
		files := againProg("example.com/app/lib example.com/app/use", "var _ = lib.Find", `lib.Find("ab12") + use.Get()`)
		files["lib/lib.go"] = "package lib\n\nimport \"regexp\"\n\nvar Word = regexp.MustCompile(`" + pattern + "`)\n\nfunc Find(s string) string { return Word.FindString(s) }\n"
		files["use/use.go"] = "package use\n\nimport \"example.com/app/lib\"\n\n" + use
		return files
	}
	const get = "func Get() string { return lib.Word.FindString(`cd34`) }\n"
	s := startOne(t, prog("[a-z]+", get))
	if got := s.Body("/"); got != "2 abcd\n" {
		t.Fatalf("the page is %q", got)
	}
	step(t, s, "used at any time", prog("[0-9]+", get), Patched, "3 1234")
	step(t, s, "used by a new variable", prog("[a-z]", get+"\nvar First = lib.Word.FindString(`x1`)\n"), Restart, "2 ac")
	step(t, s, "used at startup", prog("[0-9]", get+"\nvar First = lib.Word.FindString(`x1`)\n"), Restart, "2 13")
	because(t, s, "initial value changed, and the initialization of variables in use may have used the old one: lib.Word")
}

// TestAgainBusy changes a value all the time that many goroutines use.
func TestAgainBusy(t *testing.T) {
	prog := func(n int) map[string]string {
		var words strings.Builder
		for i := range 20 + n%7 {
			fmt.Fprintf(&words, "`%d-%d`: strings.Repeat(`x`, %d), ", n, i, i)
		}
		return againProg("strings errors sync/atomic time", `
var words = map[string]string{`+words.String()+`}

var text = strings.Repeat("x", `+fmt.Sprint(1+n%5*40)+`)

var errText = errors.New(strings.Repeat("x", `+fmt.Sprint(1+n%3*70)+`))

var bad atomic.Int64

var checking bool

func run() string {
	for range 4 {
		if !checking {
			go func() {
				for {
					check()
					time.Sleep(20 * time.Microsecond)
				}
			}()
		}
	}
	checking = true
	return ""
}

func check() {
	n := 0
	for _, w := range words {
		n += strings.Count(w, "x") - len(w)
	}
	if t := text; n != 0 || strings.Count(t, "x") != len(t) {
		bad.Add(1)
	}
	if t := errText.Error(); strings.Count(t, "x") != len(t) {
		bad.Add(1)
	}
}
`, `run() + fmt.Sprint(len(words), len(text), len(errText.Error()), bad.Load())`)
	}
	s := startOne(t, prog(0))
	s.Body("/")
	for n := 1; n <= 12; n++ {
		step(t, s, fmt.Sprint("change ", n), prog(n), Patched, fmt.Sprint(n+2, " ", 20+n%7, " ", 1+n%5*40, " ", 1+n%3*70, " 0"))
	}
}
