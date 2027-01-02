//go:build e2e

package e2e

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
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
		{"function of a table that is looked up", "strings", "var funcs = map[string]func(string) string{`a`: strings.ToUpper}\n\nfunc call(k, s string) string {\n\tif f, ok := funcs[k]; ok {\n\t\treturn f(s)\n\t}\n\treturn `none`\n}", `call("a", "Xx") + call("b", "Xx")`, "strings.ToUpper}", "strings.ToLower, `b`: strings.ToUpper}", "XXnone", "xxXX"},
		{"rows with functions", "strings", "type route struct{ path string; run func(string) string; tags []string }\n\nvar routes = []route{{strings.ToLower(`/A`), strings.ToUpper, []string{`t`}}}\n\nfunc serve(p string) string {\n\tfor _, r := range routes {\n\t\tif r.path == p {\n\t\t\treturn r.run(`Xx`) + strings.Join(r.tags, ` `)\n\t\t}\n\t}\n\treturn `none`\n}", `serve("/a") + serve("/b")`, "{`t`}}}", "{`u`}}, {`/b`, strings.ToLower, nil}}", "XXtnone", "XXuxx"},
		{"set that is only read", "", "type set map[string]bool\n\nfunc (s set) has(k string) bool { return s[k] }\n\nfunc newSet(l ...string) set {\n\ts := set{}\n\tfor _, k := range l {\n\t\ts[k] = true\n\t}\n\treturn s\n}\n\nvar roles = map[string]set{`a`: newSet(`x`)}", `fmt.Sprint(roles["a"].has("x"), roles["a"].has("y"))`, "newSet(`x`)", "newSet(`x`, `y`)", "true false", "true true"},
		{"names of fields that others assign", "strings", "type row struct{ name string; n int }\n\ntype user struct{ name string; n int }\n\nvar u user\n\nvar rows = []row{{strings.ToUpper(`a`), 1}}\n\nfunc use() (s string) {\n\tu.name = `z`\n\tu.n++\n\tfor _, r := range rows {\n\t\ts += fmt.Sprint(r.name, r.n)\n\t}\n\treturn s\n}", `use()`, ", 1}}", ", 2}, {`b`, 3}}", "A1", "A2b3"},
		{"lists in a map", "strings", "var tags = map[string][]string{`a`: strings.Fields(`x y`)}\n\nfunc all() (s string) {\n\tfor k, l := range tags {\n\t\ts += k\n\t\tfor _, t := range l {\n\t\t\ts += strings.ToUpper(t)\n\t\t}\n\t}\n\tif l, ok := tags[`a`]; ok {\n\t\ts += l[0]\n\t}\n\treturn s\n}", `all()`, "x y", "z y w", "aXYx", "aZYWz"},
		{"values of any type", "strings bytes", "var m = map[string]any{`a`: strings.ToUpper(`x`), `b`: []any{1, bytes.NewBufferString(`y`)}}", `fmt.Sprint(m)`, "`x`", "`z`", "map[a:X b:[1 y]]", "map[a:Z b:[1 y]]"},
		{"rows by their address", "strings", "type row struct{ name string; n int }\n\nfunc (r *row) text() string { return fmt.Sprint(r.name, r.n) }\n\nfunc mk(k ...string) (l []*row) {\n\tfor _, s := range k {\n\t\tl = append(l, &row{strings.ToUpper(s), 1})\n\t}\n\treturn l\n}\n\nvar rows = mk(`a`, `b`)\n\nfunc list() (s string) {\n\tfor _, r := range rows {\n\t\ts += r.text()\n\t}\n\treturn s\n}", `list()`, "`b`)", "`c`)", "A1B1", "A1C1"},
		{"set in a local variable", "strings", "type set map[string]bool\n\nfunc (s set) has(k string) bool { return s[k] }\n\nfunc perms(l string) set {\n\ts := set{}\n\tfor _, k := range strings.Fields(l) {\n\t\ts[k] = true\n\t}\n\treturn s\n}\n\nvar roles = map[string]set{`admin`: perms(`read write`)}\n\nfunc can(role, k string) bool {\n\ts, ok := roles[role]\n\treturn ok && s.has(k)\n}", "fmt.Sprint(can(`admin`, `write`))", "read write", "read", "true", "false"},
		{"struct with a lock", "sync", "type conf struct{ mu sync.Mutex; names map[string]int }\n\nfunc newConf(n int) *conf { return &conf{names: map[string]int{`a`: n}} }\n\nvar c = newConf(1)\n\nfunc (c *conf) get(k string) int {\n\tc.mu.Lock()\n\tdefer c.mu.Unlock()\n\treturn c.names[k]\n}", "fmt.Sprint(c.get(`a`))", "newConf(1)", "newConf(2)", "1", "2"},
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
		{"held elsewhere", "regexp", "var re = regexp.MustCompile(`a`)\n\ntype user struct{ re *regexp.Regexp }\n\nvar u *user\n\nfunc use() string {\n\tif u == nil {\n\t\tu = &user{re}\n\t}\n\treturn u.re.String()\n}", `use()`, "`a`", "`b`", "b", " still has something of the old one: main.re"},
		{"method value held elsewhere", "regexp", "var re = regexp.MustCompile(`a`)\n\nvar match func(string) bool\n\nfunc use(s string) bool {\n\tif match == nil {\n\t\tmatch = re.MatchString\n\t}\n\treturn match(s)\n}", `fmt.Sprint(use("b"))`, "`a`", "`b`", "true", "initial value changed, and other code has a copy of the old one: main.re"},
		{"rows with pointers that it made", "", "type kind struct{ name string }\n\ntype step struct{ kind *kind }\n\nfunc ptr[T any](v T) *T { return &v }\n\nvar steps = []step{{ptr(kind{`a`})}}\n\nvar last *kind", `func() string { if last == nil { last = steps[0].kind }; return last.name }()`, "kind{`a`}", "kind{`b`}", "b", "initial value changed, and main.last still has something of the old one: main.steps"},
		{"kept by another package", "example.com/app/use", "var f = prefix(`<`)\n\nfunc prefix(p string) func(string) string { return func(s string) string { return p + s } }\n\nfunc call() string {\n\tif use.Kept == nil {\n\t\tuse.Keep(f)\n\t}\n\treturn use.Kept(`a`)\n}", `call()`, "prefix(`<`)", "prefix(`>`)", ">a", "initial value changed, and example.com/app/use.Kept still has something of the old one: main.f"},
		{"a method keeps it", "strings", "type conf struct{ name string }\n\nvar c = &conf{strings.ToUpper(`x`)}\n\nvar get func() string\n\nfunc (c *conf) getter() func() string { return func() string { return c.name } }\n\nfunc use() string {\n\tif get == nil {\n\t\tget = c.getter()\n\t}\n\treturn get()\n}", `use()`, "`x`", "`y`", "Y", " still has something of the old one: main.c"},
		{"cache", "sync", "type cache struct {\n\tmu sync.Mutex\n\tm  map[string]int\n}\n\nfunc newCache(n int) *cache { return &cache{m: make(map[string]int, n)} }\n\nvar c = newCache(1)\n\nfunc (c *cache) hit() int { c.mu.Lock(); defer c.mu.Unlock(); c.m[`a`]++; return c.m[`a`] }", `fmt.Sprint(c.hit())`, "newCache(1)", "newCache(2)", "2", "initial value changed, and the program may have changed it since: main.c"},
		{"sync.Map", "sync", "var m = newMap(1)\n\nfunc newMap(n int) *sync.Map { m := &sync.Map{}; m.Store(1, n); return m }", `fmt.Sprint(m.Load(1))`, "newMap(1)", "newMap(2)", "2 true", "initial value changed, and computing the old one used sync.(*Map).Store, which may have left something behind: main.m"},
		{"function with a state", "", "var next = counter(1)\n\nfunc counter(n int) func() int { return func() int { n++; return n } }", `fmt.Sprint(next())`, "counter(1)", "counter(5)", "7", "initial value changed, and the program may have changed it since: main.next"},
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
		{"reads a file", "", "var home = read(`/none1`)\n\nfunc read(f string) string { _, err := os.ReadFile(f); return fmt.Sprint(f, err != nil) }", `home`, "none1", "none2", "/none2true", "initial value changed, and computing the old one used os.ReadFile, which may have left something behind: main.home"},
		{"panics", "strings", "var n = one(`x`)\n\nfunc one(s string) string { if s == `p` && visits > 0 { panic(s) }; return strings.ToUpper(s) }", `n`, "`x`", "`p`", "P", "main.n"},
		{"error that another has", "errors", "var errA = errors.New(fmt.Sprint(`a`))\n\nvar all = []error{errA}", `fmt.Sprint(errA, all[0] == errA)`, "`a`", "`b`", "b true", "main.errA"},
		{"other type of error", "errors", "var errA = errors.New(fmt.Sprint(`a`))\n\nvar _ = errors.New", `fmt.Sprint(errA)`, "errors.New(fmt.Sprint(`a`))", "fmt.Errorf(`b %w`, errors.ErrUnsupported)", "b unsupported operation", "initial value changed, and code may compare errors with the old one: main.errA"},
		{"read by one that registers", "", "var base = 1\n\nvar names []string\n\nvar id = register(base)\n\nfunc register(n int) int { names = append(names, fmt.Sprint(n)); return n }", `fmt.Sprint(id, names)`, "base = 1", "base = 2", "2 [2]", "initial value is computed from main.base, which changed, and "},
		{"method of an element", "strings", "type row struct{ name string; on bool }\n\nfunc (r *row) enable() { r.on = true }\n\nvar rows = []row{{name: strings.ToUpper(`a`)}}\n\nfunc use() string { rows[0].enable(); return fmt.Sprint(rows) }", `use()`, "`a`", "`b`", "[{B true}]", "initial value changed, and the program may have changed it since: main.rows"},
		{"method of an element in a field", "strings", "type row struct{ name string; on bool }\n\nfunc (r *row) enable() { r.on = true }\n\ntype conf struct{ rows [2]row }\n\nfunc newConf(s string) *conf { return &conf{[2]row{{name: strings.ToUpper(s)}}} }\n\nvar c = newConf(`a`)\n\nfunc use() string { for i := range c.rows { c.rows[i].enable() }; return fmt.Sprint(c.rows) }", `use()`, "newConf(`a`)", "newConf(`b`)", "[{B true} { true}]", "initial value changed, and the program may have changed it since (field on): main.c"},
		{"method of a number in a list", "", "type count int\n\nfunc (c *count) inc() { *c++ }\n\nfunc counts(n int) []count { return make([]count, n) }\n\nvar all = counts(1)\n\nfunc use() string { all[0].inc(); return fmt.Sprint(all) }", `use()`, "counts(1)", "counts(2)", "[2 0]", "initial value changed, and the program may have changed it since: main.all"},
		{"method of an embedded struct", "strings", "type toggle struct{ on bool }\n\nfunc (t *toggle) enable() { t.on = true }\n\ntype conf struct{ toggle; name string }\n\nfunc newConf(s string) *conf { return &conf{name: strings.ToUpper(s)} }\n\nvar c = newConf(`a`)\n\nfunc use() string { c.enable(); return fmt.Sprint(c.name, c.on) }", `use()`, "newConf(`a`)", "newConf(`b`)", "Btrue", "initial value changed, and the program may have changed it since (field on): main.c"},
		{"field of an embedded struct", "strings", "type toggle struct{ on bool }\n\ntype conf struct{ toggle; name string }\n\nfunc (c *conf) enable() { c.on = true }\n\nfunc newConf(s string) *conf { return &conf{name: strings.ToUpper(s)} }\n\nvar site = newConf(`a`)\n\nfunc use() string { site.enable(); return fmt.Sprint(site.name, site.on) }", `use()`, "newConf(`a`)", "newConf(`b`)", "Btrue", "initial value changed, and the program may have changed it since (field on): main.site"},
		{"array that is sliced", "crypto/sha256", "var key = sha256.Sum256([]byte(`a`))\n\nfunc use() string { copy(key[:], `xyz`); return string(key[:3]) }", `use()`, "`a`", "`b`", "xyz", "initial value changed, and the program may have changed it since: main.key"},
		{"array in a struct that is sliced", "strings", "type conf struct{ name string; key [3]byte }\n\nfunc newConf(s string) *conf { return &conf{name: strings.ToUpper(s)} }\n\nvar c = newConf(`a`)\n\nfunc use() string { copy(c.key[:], `xyz`); return c.name + fmt.Sprintf(`%s`, c.key) }", `use()`, "newConf(`a`)", "newConf(`b`)", "Bxyz", "initial value changed, and the program may have changed it since: main.c"},
		{"method of a map in a map", "net/url", "func vals(s string) url.Values { return url.Values{`k`: {s}} }\n\nvar m = map[string]url.Values{`a`: vals(`1`)}\n\nfunc use() string { m[`a`].Set(`x`, `y`); return m[`a`].Encode() }", `use()`, "vals(`1`)", "vals(`2`)", "k=2&x=y", "initial value changed, and the program may have changed it since: main.m"},
		{"method of a set in a map", "", "type set map[string]bool\n\nfunc (s set) put(k string) { s[k] = true }\n\nfunc (s set) add(k string) { s.put(k) }\n\nfunc (s set) has(k string) bool { return s[k] }\n\nfunc newSet(k string) set { return set{k: true} }\n\nvar m = map[string]set{`a`: newSet(`x`)}\n\nfunc use() string { m[`a`].add(`z`); return fmt.Sprint(m[`a`].has(`x`), m[`a`].has(`z`)) }", `use()`, "newSet(`x`)", "newSet(`y`)", "false true", "initial value changed, and the program may have changed it since: main.m"},
		{"computed from one with a changed element", "strings", "type row struct{ name string; on bool }\n\nfunc (r *row) enable() { r.on = true }\n\nvar rows = []row{{name: strings.ToUpper(`a`)}}\n\nvar first = about(`is`)\n\nfunc about(s string) string { return fmt.Sprint(rows[0].name, ` `, s, ` `, rows[0].on) }\n\nfunc use() string { rows[0].enable(); return first }", `use()`, "about(`is`)", "about(`was`)", "A was false", "initial value changed, and computing the old one used main.rows, which the program may change: main.first"},
		{"method value with a state", "", "type counter struct{ n int }\n\nfunc (c *counter) inc() int { c.n++; return c.n }\n\nfunc newCount(n int) func() int { return (&counter{n}).inc }\n\nvar next = newCount(1)", `fmt.Sprint(next())`, "newCount(1)", "newCount(5)", "7", "initial value changed, and the program may have changed it since: main.next"},
		{"error with a state", "", "type counter struct{ n int }\n\nfunc (c *counter) Error() string { c.n++; return fmt.Sprint(c.n) }\n\nfunc newErr(n int) error { return &counter{n} }\n\nvar errs = map[string]error{`a`: newErr(1)}", "errs[`a`].Error()", "newErr(1)", "newErr(5)", "7", "initial value changed, and the program may have changed it since: main.errs"},
		{"function of a table held elsewhere", "strings", "var funcs = map[string]func(string) string{`a`: strings.ToUpper}\n\nvar mux = map[string]func(string) string{}\n\nfunc use() string {\n\tif len(mux) == 0 {\n\t\tfor k, f := range funcs {\n\t\t\tmux[k] = f\n\t\t}\n\t}\n\treturn mux[`a`](`Xx`)\n}", `use()`, "ToUpper}", "ToLower}", "xx", " still has something of the old one: main.funcs"},
		{"function of a table looked up and held", "strings", "var funcs = map[string]func(string) string{`a`: strings.ToUpper}\n\nvar held func(string) string\n\nfunc use() string {\n\tif f, ok := funcs[`a`]; ok && held == nil {\n\t\tg := f\n\t\theld = g\n\t}\n\treturn held(`Xx`)\n}", `use()`, "ToUpper}", "ToLower}", "xx", "initial value changed, and main.held still has something of the old one: main.funcs"},
		{"function of a row in a closure", "strings", "type cmd struct{ name string; run func(string) string }\n\nvar cmds = []cmd{{strings.ToLower(`A`), strings.ToUpper}}\n\nvar mux = map[string]func() string{}\n\nfunc use() string {\n\tif len(mux) == 0 {\n\t\tfor _, c := range cmds {\n\t\t\tmux[c.name] = func() string { return c.run(`Xx`) }\n\t\t}\n\t}\n\treturn mux[`a`]()\n}", `use()`, "ToUpper}", "ToLower}", "xx", " still has something of the old one: main.cmds"},
		{"address of a variable held elsewhere", "slices", "type kind struct{ name string }\n\nvar one, two = kind{`one`}, kind{`two`}\n\nvar _ = &two\n\ntype step struct{ stmts []string; kind *kind }\n\nvar steps = []step{{slices.Concat([]string{`a`}, []string{`b`}), &one}}\n\nvar last *kind\n\nfunc use() string {\n\tif last == nil {\n\t\tlast = steps[0].kind\n\t}\n\treturn last.name\n}", `use()`, "&one}}", "&two}}", "two", "initial value changed, and main.last still has something of the old one: main.steps"},
		{"time zone held elsewhere", "time strings", "var zones = map[string]*time.Location{strings.ToLower(`A`): time.UTC}\n\nvar last *time.Location\n\nfunc use() string {\n\tif last == nil {\n\t\tlast = zones[`a`]\n\t}\n\treturn last.String()\n}", `use()`, "time.UTC}", "time.FixedZone(`X`, 60)}", "X", "initial value changed, and main.last still has something of the old one: main.zones"},
		{"changed by reflection", "strings reflect", "type conf struct{ Name, Env string }\n\nfunc newConf(s string) *conf { return &conf{Name: strings.ToUpper(s)} }\n\nfunc (c *conf) apply(env map[string]string) { v := reflect.ValueOf(c).Elem(); for i := range v.NumField() { if s, ok := env[v.Type().Field(i).Name]; ok { v.Field(i).SetString(s) } } }\n\nvar cur = newConf(`a`)\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tcur.apply(map[string]string{`Env`: `prod`})\n\t}\n\treturn cur.Name + cur.Env\n}", `use()`, "newConf(`a`)", "newConf(`b`)", "Bprod", "initial value changed, and the program may have changed it since: main.cur"},
		{"changed by a library", "strings bytes encoding/binary", "type head struct{ A, B uint16 }\n\nfunc newHead(s string) *head { return &head{A: uint16(len(strings.ToUpper(s)))} }\n\nfunc (h *head) load(b []byte) { var x head; x = *h; binary.Read(bytes.NewReader(b), binary.BigEndian, h); h.keep(x.A) }\n\nfunc (h *head) keep(n uint16) { _ = n }\n\nvar cur = newHead(`a`)\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tcur.load([]byte{0, 1, 0, 9})\n\t}\n\treturn fmt.Sprint(cur.B)\n}", `use()`, "newHead(`a`)", "newHead(`bb`)", "9", "initial value changed, and the program may have changed it since: main.cur"},
		{"changed in a function that a library calls", "strings slices", "type set map[string]bool\n\nfunc (s set) add(k string) { s[k] = true }\n\nfunc mk(k string) []set { return []set{{strings.ToUpper(k): true}} }\n\nvar sets = mk(`a`)\n\nfunc mark(s set) bool { s.add(`seen`); return false }\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tslices.ContainsFunc(sets, mark)\n\t}\n\treturn fmt.Sprint(sets)\n}", `use()`, "mk(`a`)", "mk(`b`)", "[map[B:true seen:true]]", "initial value changed, and the program may have changed it since: main.sets"},
		{"element changed by way of a local variable", "strings", "type item struct{ name string; stock int }\n\nfunc sell(i *item) { i.stock-- }\n\nfunc mk(k string) map[string][]item { return map[string][]item{`x`: {{strings.ToUpper(k), 5}}} }\n\nvar shelf = mk(`a`)\n\nfunc buy(s string) { items, ok := shelf[s]; if !ok { return }; for i := range items { sell(&items[i]) } }\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tbuy(`x`)\n\t}\n\treturn fmt.Sprint(shelf)\n}", `use()`, "mk(`a`)", "mk(`b`)", "map[x:[{B 4}]]", "initial value changed, and the program may have changed it since: main.shelf"},
		{"element of a list in a map in a list", "strings", "type row struct{ name string; on bool }\n\nfunc mk(k string) map[string][]row { return map[string][]row{`x`: {{name: strings.ToUpper(k)}}} }\n\ntype conf struct{ groups map[string][]row }\n\nvar confs = []conf{{mk(`a`)}}\n\nfunc enable() { for _, c := range confs { r := &c.groups[`x`][0]; r.on = true } }\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tenable()\n\t}\n\treturn fmt.Sprint(confs)\n}", `use()`, "mk(`a`)", "mk(`b`)", "[{map[x:[{B true}]]}]", "initial value changed, and the program may have changed it since: main.confs"},
		{"part of an address", "strings net", "var base = net.ParseIP(`10.0.0.1`)\n\nfunc next() string { ip := base.To4(); ip[3]++; return ip.String() }\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tnext()\n\t}\n\treturn base.String() + strings.ToUpper(``)\n}", `use()`, "10.0.0.1", "10.0.1.1", "10.0.1.2", "initial value changed, and the program may have changed it since: main.base"},
		{"map in a list", "", "func hdr(s string) http.Header { return http.Header{`X`: {s}} }\n\nvar hs = []http.Header{hdr(`1`)}\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\ths[0].Set(`Token`, `secret`)\n\t}\n\treturn hs[0].Get(`X`) + hs[0].Get(`Token`)\n}", `use()`, "hdr(`1`)", "hdr(`2`)", "2secret", "initial value changed, and the program may have changed it since: main.hs"},
		{"weak pointer", "weak strings runtime", "type conf struct{ name string }\n\nfunc newConf(s string) *conf { return &conf{strings.ToUpper(s)} }\n\nvar confs = map[string]*conf{`a`: newConf(`x`)}\n\nvar w weak.Pointer[conf]\n\nfunc (y *conf) each(f func(*conf)) { f(y) }\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tconfs[`a`].each(func(x *conf) { w = weak.Make(x) })\n\t}\n\treturn func() string { runtime.GC(); if p := w.Value(); p != nil { return p.name }; return `gone` }()\n}", `use()`, "newConf(`x`)", "newConf(`y`)", "Y", "initial value changed, and the program has weak pointers, finalizers or cleanups, which may be for the old one: main.confs"},
		{"needs the time zone of the environment", "strings time", "var when = time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC).Format(time.Kitchen)\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tos.Setenv(`TZ`, `Asia/Tokyo`)\n\t}\n\treturn when + strings.ToUpper(``)\n}", `use()`, "time.Date(2020, 1, 1, 12, 0, 0, 0, time.UTC)", "time.Unix(0, 0)", time.Unix(0, 0).Format(time.Kitchen), "initial value changed, and the program has set the local time zone: main.when"},
		{"type held elsewhere", "reflect strings", "var types = map[string]reflect.Type{strings.ToLower(`A`): reflect.TypeOf(1)}\n\ntype user struct { typ reflect.Type }\n\nvar u *user\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tu = &user{types[`a`]}\n\t}\n\treturn fmt.Sprint(u.typ)\n}", `use()`, "reflect.TypeOf(1)", "reflect.TypeOf(``)", "string", "initial value changed, and other code may have a part of the old one: main.types"},
		{"needs the working directory", "path/filepath", "var root = abs(`one`)\n\nfunc abs(s string) string { p, err := filepath.Abs(s); return fmt.Sprint(filepath.Base(p), err) }\n\nfunc use() string { os.Chdir(`/`); return root }", `use()`, "abs(`one`)", "abs(`two`)", "two<nil>", "initial value changed, and computing the new one uses filepath.Abs, but the program changes its working directory: main.root"},
		{"needs the local time zone", "time", "var epoch = time.Unix(0, 0).UTC().Format(time.RFC3339)\n\nfunc use() string { time.Local = time.UTC; return epoch }", `use()`, "Unix(0, 0)", "Unix(1, 0)", "1970-01-01T00:00:01Z", "initial value changed, and computing the new one uses time.Unix, but the program sets time.Local: main.epoch"},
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

// TestAgainLinked is about a program that the Go linker links alone, which is
// what there is without cgo. The literals of initial values have no symbols
// then, and the first one of all is where the linker has a symbol of its own.
func TestAgainLinked(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("hgo needs cgo on macOS")
	}
	t.Setenv("CGO_ENABLED", "0")
	for _, tc := range []struct {
		name, show string
		want       Verdict
		after      string
	}{
		{"read", "hs[0].Get(`X`) + hs[0].Get(`Token`)", Patched, "2"},
		{"changed", "token()", Restart, "2secret"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prog := func(n string) map[string]string {
				return againProg("", "func hdr(s string) http.Header { return http.Header{`X`: {s}} }\n\nvar hs = []http.Header{hdr(`"+n+"`)}\n\nvar done bool\n\nfunc token() string {\n\tif !done {\n\t\tdone = true\n\t\ths[0].Set(`Token`, `secret`)\n\t}\n\treturn hs[0].Get(`X`) + hs[0].Get(`Token`)\n}", tc.show)
			}
			s := startOne(t, prog("1"))
			s.Body("/")
			after := "2 "
			if tc.want == Patched {
				after = "3 "
			}
			step(t, s, "changed", prog("2"), tc.want, after+tc.after)
			if tc.want == Restart {
				because(t, s, "initial value changed, and the program may have changed it since: main.hs")
			}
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
		{"an iterator", "iter maps slices strings", "var tags = map[string]string{`a`: strings.ToUpper(`x`)}\n\nvar names iter.Seq[string]\n\nfunc list(s iter.Seq[string]) iter.Seq[string] { return s }\n\nfunc use() string {\n\tif names == nil {\n\t\tfor range 1 {\n\t\t\tnames = list(maps.Keys(tags))\n\t\t}\n\t}\n\treturn fmt.Sprint(slices.Sorted(names))\n}", `use()`, "{`a`:", "{`b`: ``, `a`:", "[a b]", " still has something of the old one: main.tags"},
		{"a method that fmt calls keeps it", "strings", conf + "var c = newConf(`a`)\n\nvar last *conf\n\nfunc (x *conf) String() string {\n\tif last == nil {\n\t\tlast = x\n\t}\n\treturn last.name\n}", `fmt.Sprint(c)`, "newConf(`a`)", "newConf(`b`)", "B", "initial value changed, and main.last" + has + "c"},
		{"a function in a copy by way of a pointer", "strings", "type options struct{ name string; greet func() string }\n\nfunc hello() string { return `hello` }\n\nfunc bye() string { return `bye` }\n\nfunc newOptions(s string, f func() string) *options { return &options{strings.ToUpper(s), f} }\n\nvar defaults = newOptions(`a`, hello)\n\ntype server struct{ opts options }\n\nfunc newServer() *server { s := &server{}; s.opts = *defaults; return s }\n\nvar srv *server\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tsrv = newServer()\n\t}\n\treturn srv.opts.greet()\n}", `use()`, "`a`, hello)", "`a`, bye)", "bye", has + "defaults"},
		{"a function in a copy that a method makes", "strings", "type options struct{ name string; greet func() string }\n\nfunc hello() string { return `hello` }\n\nfunc bye() string { return `bye` }\n\nfunc newOptions(s string, f func() string) *options { return &options{strings.ToUpper(s), f} }\n\nvar defaults = newOptions(`a`, hello)\n\nfunc (o *options) clone() *options { c := *o; return &c }\n\nvar mine *options\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tmine = defaults.clone()\n\t}\n\treturn mine.greet()\n}", `use()`, "`a`, hello)", "`a`, bye)", "bye", has + "defaults"},
		{"a function that a method of a map returns", "strings", "type commands map[string]func() string\n\nfunc hello() string { return `hello` }\n\nfunc bye() string { return `bye` }\n\nfunc (c commands) get(name string) func() string { return c[name] }\n\nfunc mk(f func() string) commands { return commands{`a`: f} }\n\nvar cmds = mk(hello)\n\ntype server struct{ run func() string }\n\nvar srv server\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tsrv.run = cmds.get(strings.ToLower(`A`))\n\t}\n\treturn srv.run()\n}", `use()`, "mk(hello)", "mk(bye)", "bye", "initial value changed, and main.srv still has something of the old one: main.cmds"},
		{"a method of a copy with a function", "strings net/http/httptest", "type route struct{ path string; text func() string }\n\nfunc hello() string { return `hello` }\n\nfunc bye() string { return `bye` }\n\nfunc mk(p string, f func() string) route { return route{strings.ToLower(p), f} }\n\nvar routes = []route{mk(`/A`, hello)}\n\nvar mux = http.NewServeMux()\n\nfunc (r route) handler() http.HandlerFunc { return func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, r.path, r.text()) } }\n\nfunc try(p string) string { w := httptest.NewRecorder(); mux.ServeHTTP(w, httptest.NewRequest(`GET`, p, nil)); return w.Body.String() }\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tfor _, r := range routes { mux.HandleFunc(r.path, r.handler()) }\n\t}\n\treturn try(`/a`)\n}", `use()`, "`/A`, hello)", "`/A`, bye)", "/abye", has + "routes"},
		{"a function that a library was given", "strings slices", "func hello() string { return `hello` }\n\nfunc bye() string { return `bye` }\n\nfunc mk(p string, f func() string) []func() string { strings.ToLower(p); return []func() string{f} }\n\nvar hooks = mk(`A`, hello)\n\nvar saved func() string\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tslices.IndexFunc(hooks, func(h func() string) bool { if h() != `` { saved = h; return true }; return false })\n\t}\n\treturn saved()\n}", `use()`, "mk(`A`, hello)", "mk(`A`, bye)", "bye", "initial value changed, and main.saved still has something of the old one: main.hooks"},
		{"the address of a variable as a key", "strings", "type plan struct{ name string }\n\nvar free, pro = plan{`free`}, plan{`pro`}\n\nfunc pick(s string) *plan { if s == `free` { return &free }; return &pro }\n\ntype conf struct{ name string; plan *plan }\n\nfunc newConf(s string) *conf { return &conf{strings.ToUpper(s), pick(s)} }\n\nvar cur = newConf(`free`)\n\nvar users = map[*plan]int{}\n\nvar done bool\n\nfunc use() string {\n\tif !done {\n\t\tdone = true\n\t\tusers[cur.plan]++\n\t}\n\treturn fmt.Sprint(users[&free], users[&pro])\n}", `use()`, "newConf(`free`)", "newConf(`pro`)", "0 1", has + "cur"},
		{"row added to a table of functions", "strings", "type command struct{ name string; run func() string }\n\nfunc hello() string { return `hello` }\n\nfunc bye() string { return `bye` }\n\nfunc build(names ...string) (cs []command) {\n\tfor i, n := range names {\n\t\tcs = append(cs, command{strings.ToLower(n), []func() string{hello, bye}[i%2]})\n\t}\n\treturn cs\n}\n\nvar commands = build(`A`)\n\nvar index map[string]func() string\n\nfunc use() string {\n\tif index == nil {\n\t\tindex = map[string]func() string{}\n\t\tfor _, c := range commands {\n\t\t\tindex[c.name] = c.run\n\t\t}\n\t}\n\treturn fmt.Sprint(len(index))\n}", "use()", "build(`A`)", "build(`A`, `B`)", "2", has + "commands"},
		{"function that others had before", "strings", "type conf struct{ name string; greet func() string }\n\nfunc hello() string { return `hello` }\n\nfunc bye() string { return `bye` }\n\nfunc mk(s string) *conf {\n\tif n := strings.ToLower(s); n == `b` {\n\t\treturn &conf{n, bye}\n\t}\n\treturn &conf{`a`, hello}\n}\n\nvar cfg = mk(`A`)\n\nvar action = hello\n\nvar set bool\n\nfunc use() string {\n\tif !set {\n\t\taction, set = cfg.greet, true\n\t}\n\treturn action()\n}", "use()", "mk(`A`)", "mk(`B`)", "bye", "initial value changed, and main.action still has something of the old one: main.cfg"},
		{"variable that others had before", "strings", "type theme struct{ color string }\n\nvar light, dark = theme{`white`}, theme{`black`}\n\nfunc named(s string) *theme {\n\tif strings.ToLower(s) == `light` {\n\t\treturn &light\n\t}\n\treturn &dark\n}\n\nvar configured = named(`LIGHT`)\n\nvar current = &light\n\nvar set bool\n\nfunc use() string {\n\tif !set {\n\t\tcurrent, set = configured, true\n\t}\n\treturn current.color\n}", "use()", "`LIGHT`)", "`DARK`)", "black", "initial value changed, and main.current still has something of the old one: main.configured"},
		{"empty struct in an interface", "strings", "type lang interface{ hello() string }\n\ntype english struct{}\n\nfunc (english) hello() string { return `hello` }\n\ntype german struct{}\n\nfunc (german) hello() string { return `hallo` }\n\nfunc pick(s string) lang {\n\tif strings.ToLower(s) == `en` {\n\t\treturn english{}\n\t}\n\treturn german{}\n}\n\nvar def = pick(`EN`)\n\nvar cur lang\n\nfunc use() string {\n\tif cur == nil {\n\t\tcur = def\n\t}\n\treturn cur.hello()\n}", "use()", "`EN`)", "`DE`)", "hallo", "initial value changed, and there is no telling what still uses the old one: main.def"},
		{"pointer to an empty struct", "strings", "type store interface{ kind() string }\n\ntype mem struct{}\n\nfunc (*mem) kind() string { return `mem` }\n\ntype nop struct{}\n\nfunc (*nop) kind() string { return `nop` }\n\nfunc open(s string) store {\n\tif strings.ToLower(s) == `mem` {\n\t\treturn &mem{}\n\t}\n\treturn &nop{}\n}\n\nvar db = open(`MEM`)\n\nvar cur store\n\nfunc use() string {\n\tif cur == nil {\n\t\tcur = db\n\t}\n\treturn cur.kind()\n}", "use()", "`MEM`)", "`NOP`)", "nop", "initial value changed, and there is no telling what still uses the old one: main.db"},
		{"small number with methods", "strings", "type shape interface{ sides() string }\n\ntype square uint8\n\nfunc (square) sides() string { return `four` }\n\ntype tri uint8\n\nfunc (tri) sides() string { return `three` }\n\nfunc pick(s string) shape {\n\tif strings.ToLower(s) == `sq` {\n\t\treturn square(1)\n\t}\n\treturn tri(1)\n}\n\nvar def = pick(`SQ`)\n\nvar cur shape\n\nfunc use() string {\n\tif cur == nil {\n\t\tcur = def\n\t}\n\treturn cur.sides()\n}", "use()", "`SQ`)", "`TR`)", "three", "initial value changed, and there is no telling what still uses the old one: main.def"},
		{"template changed through its struct", "strings html/template", "type views struct{ *template.Template }\n\nfunc parse(s string) *template.Template {\n\treturn template.Must(template.New(`p`).Parse(strings.ToUpper(s)))\n}\n\nvar pages = &views{parse(`a`)}\n\nfunc add(v *views) { template.Must(v.New(`extra`).Parse(`E`)) }\n\nvar set bool\n\nfunc use() string {\n\tif !set {\n\t\tadd(pages)\n\t\tset = true\n\t}\n\tvar b strings.Builder\n\tif err := pages.ExecuteTemplate(&b, `extra`, nil); err != nil {\n\t\treturn `none`\n\t}\n\tpages.ExecuteTemplate(&b, `p`, nil)\n\treturn b.String()\n}", "use()", "parse(`a`)", "parse(`b`)", "EB", "initial value changed, and the program may have changed it since (field Template): main.pages"},
		{"time zone of a time", "strings time", "type event struct{ when time.Time }\n\nfunc at(z string, off int) time.Time {\n\treturn time.Date(2027, 1, 1, 12, 0, 0, 0, time.FixedZone(strings.ToUpper(z), off))\n}\n\nvar launch = event{at(`a`, 3600)}\n\nvar zone *time.Location\n\nfunc use() string {\n\tif zone == nil {\n\t\tzone = launch.when.Location()\n\t}\n\treturn zone.String()\n}", "use()", "at(`a`, 3600)", "at(`b`, 7200)", "B", "initial value changed, and main.zone still has something of the old one: main.launch"},
		{"type in another interface", "reflect", "type field struct{ kind fmt.Stringer }\n\nfunc typeOf(v any) fmt.Stringer { return reflect.TypeOf(v) }\n\nvar fields = []field{{typeOf(1)}}\n\nvar held fmt.Stringer\n\nfunc use() string {\n\tif held == nil {\n\t\theld = fields[0].kind\n\t}\n\treturn held.String()\n}", "use()", "typeOf(1)", "typeOf(`x`)", "string", "initial value changed, and there is no telling what still uses the old one: main.fields"},
		{"a goroutine in a closure", "strings time", conf + "var c = newConf(`a`)\n\nfunc (c *conf) loop() { for { last = c.name; time.Sleep(time.Millisecond) } }\n\nvar last string\n\nfunc start() { go func() { run(); _ = 1 }() }\n\nfunc run() { c.loop() }\n\nfunc use() string {\n\tif last == `` {\n\t\tstart()\n\t}\n\ttime.Sleep(50 * time.Millisecond)\n\treturn last\n}", `use()`, "newConf(`a`)", "newConf(`b`)", "B", "main.c"},
		{"a goroutine in a function", "time", "func newLoop(s string) func() { return func() { for { last = s; time.Sleep(time.Millisecond) } } }\n\nvar loop = newLoop(`a`)\n\nvar last string\n\nfunc start() { go func() { loop() }() }\n\nfunc use() string {\n\tif last == `` {\n\t\tstart()\n\t}\n\ttime.Sleep(50 * time.Millisecond)\n\treturn last\n}", `use()`, "newLoop(`a`)", "newLoop(`b`)", "b", "a goroutine in main.newLoop.func1" + has + "loop"},
		{"numbers in the program's image", "strings", "type plan struct{ name string; days []int }\n\nvar plans = []plan{{strings.ToUpper(`free`), []int{1, 2}}}\n\ntype user struct{ plan plan }\n\nvar cur *user\n\nfunc use() *user {\n\tif cur == nil {\n\t\tfor _, x := range plans {\n\t\t\tcur = &user{plan: x}\n\t\t}\n\t}\n\treturn cur\n}", `fmt.Sprint(use().plan.days)`, "{1, 2}", "{1, 2, 3}", "[1 2 3]", has + "plans"},
		{"a part of another variable", "strings", "var all = [3]string{strings.ToUpper(`a`), `b`, `c`}\n\nvar top = all[:2]", `fmt.Sprint(all, top)`, "(`a`)", "(`z`)", "[Z b c] [Z b]", "initial value is computed from main.all, which changed, and computing the old one used main.all, which the program may change: main.top"},
		{"a part of an array of numbers", "crypto/sha256", "var key = sha256.Sum256([]byte(`a`))\n\nvar short = key[:2]", `fmt.Sprint(short)`, "(`a`)", "(`b`)", "[62 35]", "initial value is computed from main.key, which changed, and computing the old one used main.key, which the program may change: main.short"},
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
