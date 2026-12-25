//go:build e2e

package e2e

import (
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

const (
	debuggedMain = `package main

import (
	"fmt"
	"net/http"
	"os"

	"debugged/shop"
)

func handle(w http.ResponseWriter, r *http.Request) {
	sum := shop.Total([]int{3, 4})
	fmt.Fprint(w, shop.Last(sum))
}

func main() {
	http.HandleFunc("/", handle)
	http.ListenAndServe(os.Args[1], nil)
}
`
	debuggedShop = `package shop

const fee = 100

func Total(prices []int) (sum int) {
	for _, p := range prices {
		sum += twice(p)
	}
	return sum
}

func twice(n int) int {
	r := n * 2
	return r
}

func Last(n int) int {
	return n
}
`
)

type delveState struct {
	CurrentThread *struct {
		File     string
		Line     int
		Function *struct{ Name string }
	}
	Exited bool
}

func (s delveState) String() string {
	if t := s.CurrentThread; t != nil && t.Function != nil {
		return fmt.Sprintf("%s %s:%d", t.Function.Name, filepath.Base(t.File), t.Line)
	}
	return fmt.Sprintf("no function (exited: %v)", s.Exited)
}

// command runs next, step, stepOut or continue, and returns where the program
// stands then.
func (d *delve) command(name string) string {
	d.t.Helper()
	var reply struct{ State delveState }
	done := make(chan error, 1)
	go func() { done <- d.c.Call("RPCServer.Command", map[string]any{"name": name}, &reply) }()
	select {
	case err := <-done:
		if err != nil {
			d.t.Fatalf("dlv %s: %v", name, err)
		}
	case <-time.After(30 * time.Second):
		d.t.Fatalf("dlv %s: the program did not stop", name)
	}
	return reply.State.String()
}

func (d *delve) state() string {
	d.t.Helper()
	var reply struct{ State delveState }
	d.call("State", map[string]any{"NonBlocking": true}, &reply)
	return reply.State.String()
}

type delveVariable struct {
	Name, Type, Value, Unreadable string
	Children                      []delveVariable
}

func (v delveVariable) String() string {
	s := v.Value
	if v.Unreadable != "" {
		s = "unreadable: " + v.Unreadable
	}
	if len(v.Children) > 0 {
		s = "" // the address, for a pointer
		var in []string
		for _, c := range v.Children {
			in = append(in, c.String())
		}
		s += "{" + strings.Join(in, " ") + "}"
	}
	if v.Name != "" {
		s = v.Name + "=" + s
	}
	return s
}

// variables returns the arguments and results of the function that the
// program stands in, and its local variables.
func (d *delve) variables() string {
	d.t.Helper()
	arg := map[string]any{
		"Scope": map[string]any{"GoroutineID": -1},
		"Cfg":   map[string]any{"FollowPointers": true, "MaxVariableRecurse": 2, "MaxStringLen": 64, "MaxArrayValues": 64, "MaxStructFields": -1},
	}
	var args struct{ Args []delveVariable }
	d.call("ListFunctionArgs", arg, &args)
	var locals struct{ Variables []delveVariable }
	d.call("ListLocalVars", arg, &locals)
	var out []string
	for _, v := range append(args.Args, locals.Variables...) {
		out = append(out, v.String())
	}
	return strings.Join(out, ", ")
}

func (d *delve) eval(expr string) string {
	d.t.Helper()
	var reply struct{ Variable delveVariable }
	d.call("Eval", map[string]any{"Scope": map[string]any{"GoroutineID": -1}, "Expr": expr}, &reply)
	return reply.Variable.Value
}

// stack returns the first functions of the stack.
func (d *delve) stack(n int) (out []string) {
	d.t.Helper()
	var reply struct {
		Locations []struct {
			Line     int
			Function *struct{ Name string }
		}
	}
	d.call("Stacktrace", map[string]any{"Id": -1, "Depth": n}, &reply)
	for _, l := range reply.Locations {
		name := "?"
		if l.Function != nil {
			// While a debugger is attached, functions that moved have a name
			// with an invisible character.
			name = strings.TrimSuffix(l.Function.Name, "\u200b")
		}
		out = append(out, fmt.Sprintf("%s:%d", name, l.Line))
	}
	return out[:min(n, len(out))]
}

// setLine sets a breakpoint, and returns its id and where it is.
func (d *delve) setLine(file string, line int) (id int, addrs []uint64) {
	d.t.Helper()
	var reply struct {
		Breakpoint struct {
			ID    int `json:"id"`
			Addrs []uint64
		}
	}
	d.call("CreateBreakpoint", map[string]any{"Breakpoint": map[string]any{"file": file, "line": line}}, &reply)
	return reply.Breakpoint.ID, reply.Breakpoint.Addrs
}

// TestDebugPatched debugs patched functions with an unmodified Delve.
func TestDebugPatched(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("debuggers see patched functions only on Linux")
	}
	if _, err := exec.LookPath("dlv"); err != nil {
		t.Skip("needs dlv (github.com/go-delve/delve)")
	}
	t.Run("static", func(t *testing.T) { testDebugPatched(t, "0") })
	t.Run("dynamic", func(t *testing.T) {
		if _, err := exec.LookPath("gcc"); err != nil {
			t.Skip("needs gcc")
		}
		testDebugPatched(t, "1")
	})
}

// TestDebugAgain: a patch is undone, and then the program has to start again.
// The go command would not link it once more, but hgo has changed the file.
func TestDebugAgain(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("debuggers see patched functions only on Linux")
	}
	const decls = `
func init() {
	http.HandleFunc("/exec", func(w http.ResponseWriter, r *http.Request) {
		exe, _ := os.Executable()
		fmt.Fprint(w, syscall.Exec(exe, os.Args, os.Environ()))
	})
}
`
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.25\n",
		"main.go": serve("\t\"syscall\"", `"v1"`, decls),
	})
	addr := freeAddr(t)
	s := StartFlags(t, dir, ".", addr, []string{"-debug"}, addr)
	verdict := func(want Verdict, page string) {
		t.Helper()
		if v, d := s.Verdict(); v != want || s.Body("/") != page {
			t.Fatalf("%s %s, %q; want %s and %q", v, d, s.Body("/"), want, page)
		}
	}
	s.Save([]Replace{{"main.go", `"v1"`, `"v2"`}}, false)
	verdict(Patched, "v2\n")
	s.Save([]Replace{{"main.go", `"v2"`, `"v1"`}}, false)
	verdict(Patched, "v1\n")
	s.Get("/exec")
	verdict(Restart, "v1\n")
	s.Save([]Replace{{"main.go", `"v1"`, `"v3"`}}, false)
	verdict(Patched, "v3\n")
	if strings.Contains(s.Log(), "won't see") {
		t.Errorf("no debug information:\n%s", s.Log())
	}
}

// TestDebugRestart: a program goes on if the build for its restart fails, and
// with it the debug information of its patches. The next one has its own.
func TestDebugRestart(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("debuggers see patched functions only on Linux")
	}
	if _, err := exec.LookPath("dlv"); err != nil {
		t.Skip("needs dlv (github.com/go-delve/delve)")
	}
	dir := t.TempDir()
	shop := filepath.Join(dir, "shop", "shop.go")
	mainWith := func(decls string) map[string]string { return map[string]string{"main.go": debuggedMain + decls} }
	writeFiles(t, dir, map[string]string{"go.mod": "module debugged\n\ngo 1.25\n", "shop/shop.go": debuggedShop, "empty.s": ""})
	writeFiles(t, dir, mainWith("\nvar state = 1\n"))
	addr := freeAddr(t)
	s := StartFlags(t, dir, ".", addr, []string{"-debug"}, addr)
	wait := func(pattern string) string {
		t.Helper()
		line, ok := s.Wait(regexp.MustCompile(pattern), 2*time.Minute)
		if !ok {
			t.Fatalf("hgo did not print %q\n%s", pattern, s.Log())
		}
		return line
	}
	patch := func(old, new string) {
		t.Helper()
		s.Save([]Replace{{"shop/shop.go", old, new}}, false)
		wait(`^hgo ✓ patched`)
		wait(`^ +debug information: \d+ files?,`)
	}
	pid := func(line string) int {
		n, err := strconv.Atoi(pidRE.FindStringSubmatch(line)[1])
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// check breaks at a line of twice.
	check := func(when string, pid, line int, want string) {
		t.Helper()
		d := attach(t, pid)
		if _, addrs := d.setLine(shop, line); len(addrs) != 1 {
			t.Fatalf("%s: a breakpoint in %d places", when, len(addrs))
		}
		d.cont()
		go s.Get("/")
		d.stopped()
		if got := d.state() + ", " + d.variables(); got != fmt.Sprintf("debugged/shop.twice shop.go:%d, %s", line, want) {
			t.Errorf("%s: at %s, want %s", when, got, want)
		}
		d.call("Detach", map[string]any{"Kill": false}, &struct{}{})
	}

	old := pid(s.Log())
	patch("\tr := n * 2\n", "\textra := 1\n\tr := n*2 + extra\n")
	ret := 1 + strings.Count(debuggedShop[:strings.Index(debuggedShop, "\treturn r\n")], "\n")
	check("patched", old, ret+1, "n=3, ~r0=0, extra=1, r=7")
	// This compiles, and can't be linked.
	writeFiles(t, dir, mainWith("\nvar state = missing()\n\nfunc missing() int\n"))
	wait(`^hgo · the old program goes on`)
	check("after a build that failed", old, ret+1, "n=3, ~r0=0, extra=1, r=7")
	check("attached again", old, ret+1, "n=3, ~r0=0, extra=1, r=7")
	writeFiles(t, dir, mainWith("\nvar state = 2\n"))
	next := pid(wait(`^hgo ● watching`))
	s.waitServing()
	check("the next program", next, ret+1, "n=3, ~r0=0, extra=1, r=7")
	patch("\textra := 1\n", "\textra := 1\n\textra++\n")
	check("the next program, patched", next, ret+2, "n=3, ~r0=0, extra=2, r=8")
	if strings.Contains(s.Log(), "won't see") || strings.Contains(s.Log(), "may show") {
		t.Errorf("no debug information:\n%s", s.Log())
	}
}

func testDebugPatched(t *testing.T, cgo string) {
	t.Setenv("CGO_ENABLED", cgo)
	dir := t.TempDir()
	shop := filepath.Join(dir, "shop", "shop.go")
	src := debuggedShop
	writeFiles(t, dir, map[string]string{"go.mod": "module debugged\n\ngo 1.25\n", "main.go": debuggedMain, "shop/shop.go": src})
	addr := freeAddr(t)
	s := StartFlags(t, dir, ".", addr, []string{"-debug"}, addr)
	pid, err := strconv.Atoi(pidRE.FindStringSubmatch(s.Log())[1])
	if err != nil {
		t.Fatal(err)
	}
	expect := func(pattern string) {
		t.Helper()
		if line, ok := s.Wait(regexp.MustCompile(pattern), 30*time.Second); !ok {
			t.Fatalf("hgo did not print %q (last line: %q)\n%s", pattern, line, s.Log())
		}
	}
	// save edits shop.go and waits until the debugger's files are there too.
	save := func(oldnew ...string) {
		t.Helper()
		for i := 0; i < len(oldnew); i += 2 {
			if strings.Count(src, oldnew[i]) != 1 {
				t.Fatalf("%q is not in shop.go once", oldnew[i])
			}
			src = strings.Replace(src, oldnew[i], oldnew[i+1], 1)
		}
		writeFiles(t, dir, map[string]string{"shop/shop.go": src})
		expect(`^hgo ✓ patched`)
		expect(`^ +debug information: \d+ files?,`)
	}
	line := func(text string) int {
		t.Helper()
		i := strings.Index(src, text)
		if i < 0 || strings.Count(src, text) != 1 {
			t.Fatalf("%q is not in shop.go once", text)
		}
		return 1 + strings.Count(src[:i], "\n")
	}
	at := func(function, text string) string {
		return fmt.Sprintf("debugged/shop.%s shop.go:%d", function, line(text))
	}
	equal := func(what string, got, want any) {
		t.Helper()
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("%s:\n got %v\nwant %v", what, got, want)
		}
	}
	got := make(chan string, 1)
	get := func() {
		c := http.Client{Timeout: time.Minute} // it waits while the program stands
		resp, err := c.Get(s.base + "/")
		if err != nil {
			got <- err.Error()
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		got <- string(b)
	}
	answer := func(want string) {
		t.Helper()
		select {
		case b := <-got:
			equal("the answer", b, want)
		case <-time.After(30 * time.Second):
			t.Fatal("no answer")
		}
	}

	// Patched before the debugger attaches: a new type, and more lines.
	save("package shop\n", "package shop\n\ntype bill struct {\n\tn    int\n\tlast *bill\n}\n",
		"\t\tsum += twice(p)\n", "\t\tb := &bill{n: twice(p)}\n\t\tb.last = &bill{n: p}\n\t\tsum += b.n + fee\n")
	d := attach(t, pid)
	id, addrs := d.setLine(shop, line("b := &bill"))
	equal("places of the breakpoint", len(addrs), 1)
	d.cont()
	go get()
	d.stopped()
	equal("break", d.state(), at("Total", "b := &bill"))
	equal("variables", d.variables(), "prices={3 4}, sum=0, p=3")
	equal("stack", d.stack(2), fmt.Sprintf("[debugged/shop.Total:%d main.handle:12]", line("b := &bill")))
	equal("step into a function that moved", d.command("step"), at("twice", "func twice"))
	equal("next", d.command("next"), at("twice", "r := n * 2"))
	equal("next", d.command("next"), at("twice", "return r"))
	equal("variables", d.variables(), "n=3, ~r0=0, r=6")
	equal("step out", d.command("stepOut"), at("Total", "b := &bill"))
	equal("next", d.command("next"), at("Total", "b.last ="))
	equal("next", d.command("next"), at("Total", "sum += b.n"))
	if v := d.variables(); !regexp.MustCompile(`^prices=\{3 4\}, sum=0, p=3, b=\{\{n=6 last=\{\{n=3 last=.*\}\}\}\}$`).MatchString(v) {
		t.Fatalf("variables: %s", v)
	}
	equal("continue", d.command("continue"), at("Total", "b := &bill"))
	equal("variables", d.variables(), "prices={3 4}, sum=106, p=4")

	// Patched while it is attached.
	d.cont()
	answer("214")
	save("func Total(", "// Total adds up.\nfunc Total(", "const fee = 100\n", "const fee = 1000\n",
		"sum += b.n + fee\n", "extra := b.n + fee\n\t\tsum += extra\n")
	expect(`^ +breakpoints in the old code of shop\.Total: remove them and set them again$`)
	expect(`^hgo ! the debugger has the old value of shop\.fee: attach it again$`)
	expect(`^ +lines moved in shop\.go: attach the debugger again`)
	go get()
	answer("2014") // the breakpoint is in the old code
	d.halt()
	d.clear(id)
	id, addrs = d.setLine(shop, line("sum += extra"))
	equal("places of the breakpoint", len(addrs), 1)
	d.cont()
	go get()
	d.stopped()
	equal("break", d.state(), at("Total", "sum += extra"))
	if v := d.variables(); !strings.HasPrefix(v, "prices={3 4}, sum=0, p=3, ") || !strings.Contains(v, "extra=1006") {
		t.Fatalf("variables: %s", v)
	}
	equal("next", d.command("next"), at("Total", "for _, p := range"))
	equal("next", d.command("next"), at("Total", "b := &bill"))
	equal("step", strings.ReplaceAll(d.command("step"), "\u200b", ""), at("twice", "func twice"))
	equal("stack", d.stack(3), fmt.Sprintf("[debugged/shop.twice:%d debugged/shop.Total:%d main.handle:12]", line("func twice"), line("b := &bill")))
	d.clear(id)
	d.cont()
	answer("2014")

	// The same function again.
	save("const fee = 1000\n", "const fee = 5000\n")
	d.halt()
	id, addrs = d.setLine(shop, line("sum += extra"))
	equal("places of the breakpoint", len(addrs), 1)
	d.cont()
	go get()
	d.stopped()
	if v := d.variables(); !strings.Contains(v, "extra=5006") {
		t.Fatalf("variables: %s", v)
	}
	d.clear(id)
	d.cont()
	answer("10014")
	d.halt()
	d.call("Detach", map[string]any{"Kill": false}, &struct{}{})

	// Gone, and back after another save.
	save("r := n * 2\n", "r := n * 3\n\tr++\n")
	d = attach(t, pid)
	for _, f := range []string{"r++", "sum += extra", "return n\n"} { // the last did not change
		_, addrs = d.setLine(shop, line(f))
		equal("places of the breakpoint at "+f, len(addrs), 1)
	}
	d.cont()
	go get()
	d.stopped()
	equal("break", d.state(), at("twice", "r++"))
	equal("variables", d.variables(), "n=3, ~r0=0, r=9")
	equal("the constant", d.eval("fee"), "5000")
	equal("continue", d.command("continue"), at("Total", "sum += extra"))
	d.call("Detach", map[string]any{"Kill": false}, &struct{}{})
	answer("10023")
	if n := strings.Count(s.Log(), "● watching"); n != 1 {
		t.Errorf("the program was started %d times", n)
	}
	if n := strings.Count(s.Log(), "\nhgo !"); n != 2 { // of the constant
		t.Errorf("hgo warns %d times:\n%s", n, s.Log())
	}
}
