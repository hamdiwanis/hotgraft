//go:build e2e

package e2e

import (
	"os/exec"
	"runtime"
	"strings"
	"testing"
	"time"
)

// multiMain is a program of three packages: main, store, and lib.v1, whose
// import path has a dot in its last element.
const multiMain = `package main

import (
	"fmt"
	"net/http"
	"os"

	lib "example.com/multi/lib.v1"
	"example.com/multi/store"
)

var inits int

func init() { inits++ }

func limit() int { return store.Limit }

func pair() string { p := store.MakePair(); return fmt.Sprintf("A=%d B=%d", p.A, p.B) }

func main() {
	http.HandleFunc("/a", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, store.Name()+" "+lib.Hello())
	})
	http.HandleFunc("/c", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, limit()) })
	http.HandleFunc("/p", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, pair()) })
	http.HandleFunc("/i", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, inits) })
	if err := http.ListenAndServe(os.Args[1], nil); err != nil {
		panic(err)
	}
}
`

const multiStore = `package store

const Limit = 10

type Pair struct {
	A, B int
}

func Name() string { return "store-v1" }

func MakePair() Pair { return Pair{A: 1, B: 2} }
`

// TestPackages edits a program across packages: constants and new functions
// other packages use, a package path with a dot, saves that break one
// package, and changes that need a restart.
func TestPackages(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":         "module example.com/multi\n\ngo 1.25\n",
		"main.go":        multiMain,
		"store/store.go": multiStore,
		"lib.v1/lib.go":  "package lib\n\nfunc Hello() string { return \"lib-v1\" }\n",
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	r := func(file, old, new string) Replace { return Replace{file, old, new} }
	typeChange := Patched
	if hgoIsOlder(t) {
		typeChange = Restart
	}
	RunEdits(t, s, []Edit{
		{Name: "package path with a dot",
			Saves: []Replace{r("lib.v1/lib.go", `"lib-v1"`, `"lib-v2"`)},
			Want:  Patched, Check: func() bool { return s.Body("/a") == "store-v1 lib-v2" }},
		{Name: "constant used by another package",
			Saves: []Replace{r("store/store.go", "Limit = 10", "Limit = 20")},
			Want:  Patched, Check: func() bool { return s.Body("/c") == "20" }},
		{Name: "new function called from another package",
			Saves: []Replace{
				r("store/store.go", "func MakePair", "func Extra() string { return \"+x1\" }\n\nfunc MakePair"),
				r("main.go", `store.Name()+" "`, `store.Name()+store.Extra()+" "`)},
			Want: Patched, Check: func() bool { return s.Body("/a") == "store-v1+x1 lib-v1" }},
		{Name: "new method with a value receiver, not called yet",
			Saves: []Replace{r("store/store.go", "func MakePair", "func (p Pair) Sum() int { return p.A + p.B }\n\nfunc MakePair")},
			Want:  NoChange},
		{Name: "the same, called from another package",
			Saves: []Replace{
				r("store/store.go", "func MakePair", "func (p Pair) Sum() int { return p.A + p.B }\n\nfunc MakePair"),
				r("main.go", "p.A, p.B)", "p.Sum(), p.B)")},
			Want: Patched, Check: func() bool { return s.Body("/p") == "A=3 B=2" }},
		{Name: "new method with a pointer receiver, not called yet",
			Saves: []Replace{r("store/store.go", "func MakePair", "func (p *Pair) Swap() { p.A, p.B = p.B, p.A }\n\nfunc MakePair")},
			Want:  NoChange},
		{Name: "type change",
			Saves: []Replace{r("store/store.go", "A, B int", "B, A int")},
			Want:  typeChange, Check: func() bool { return s.Body("/p") == "A=1 B=2" }},
		{Name: "init change",
			Saves: []Replace{r("main.go", "inits++", "inits += 2")},
			Want:  Restart, Check: func() bool { return s.Body("/i") == "2" }},
		{Name: "signature change with callers updated",
			Saves: []Replace{
				r("store/store.go", "func Name() string", "func Name(n int) string"),
				r("main.go", "store.Name()", "store.Name(1)")},
			Want: Patched, Check: func() bool { return s.Body("/a") == "store-v1 lib-v1" }},
	})

	if why := "which is older than the program's Go; install hgo again"; strings.Contains(s.Log(), why) != (typeChange == Restart) {
		t.Errorf("hgo says %q: %v", why, typeChange != Restart)
	}

	// A function added by a patch can be patched again.
	add := []Replace{
		r("store/store.go", "func MakePair", "func Extra() string { return \"+x1\" }\n\nfunc MakePair"),
		r("main.go", `store.Name()+" "`, `store.Name()+store.Extra()+" "`),
	}
	s.Save(add, false)
	if v, d := s.Verdict(); v != Patched {
		t.Fatalf("adding Extra: %s %s", v, d)
	}
	again := []Replace{r("store/store.go", `"+x1"`, `"+x2"`)}
	s.Save(again, false)
	if v, d := s.Verdict(); v != Patched || s.Body("/a") != "store-v1+x2 lib-v1" {
		t.Fatalf("editing Extra again: %s %s, /a = %q", v, d, s.Body("/a"))
	}

	// One save breaks store and edits main: nothing is applied. Fixing store
	// applies both.
	broken := []Replace{r("store/store.go", `return "+x2"`, `return x2`)}
	s.Save(append([]Replace{r("main.go", `"A=%d B=%d"`, `"a=%d b=%d"`)}, broken...), false)
	if v, d := s.Verdict(); v != Refused {
		t.Fatalf("broken save: %s %s", v, d)
	}
	s.Save(broken, true)
	if v, d := s.Verdict(); v != Patched {
		t.Fatalf("after the fix: %s %s", v, d)
	}
	if got := s.Body("/p"); got != "a=1 b=2" {
		t.Errorf("main's edit from the broken save: /p = %q, want \"a=1 b=2\"", got)
	}
}

// TestOldGoLine runs a module whose go line predates per-iteration loop
// variables (Go 1.22): the program must keep its module's semantics, as
// with go run.
func TestOldGoLine(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod": "module example.com/old\n\ngo 1.21\n",
		"main.go": strings.Replace(strings.Replace(serverMain, "%s)", ")", 1), "%s", "loops()", 1) + `
func loops() string {
	var fns []func() int
	for i := 0; i < 3; i++ {
		fns = append(fns, func() int { return i })
	}
	return fmt.Sprintf("v1 %d%d%d", fns[0](), fns[1](), fns[2]())
}
`,
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	if got := s.Body("/"); got != "v1 333\n" {
		t.Fatalf("before any patch: %q, want \"v1 333\\n\" (one loop variable, as in Go 1.21)", got)
	}
	RunEdits(t, s, []Edit{
		{Name: "patched loop keeps the module's semantics",
			Saves: []Replace{{"main.go", `"v1 %d%d%d"`, `"v2 %d%d%d"`}},
			Want:  Patched, Check: func() bool { return s.Body("/") == "v2 333\n" }},
	})
}

// TestAssembly patches a function that calls an assembly function: the
// patch must call it with the assembly ABI.
func TestAssembly(t *testing.T) {
	var asm string
	switch runtime.GOARCH {
	case "amd64":
		asm = "#include \"textflag.h\"\n\nTEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVQ a+0(FP), AX\n\tADDQ b+8(FP), AX\n\tMOVQ AX, ret+16(FP)\n\tRET\n"
	case "arm64":
		asm = "#include \"textflag.h\"\n\nTEXT ·Add(SB), NOSPLIT, $0-24\n\tMOVD a+0(FP), R0\n\tMOVD b+8(FP), R1\n\tADD R1, R0, R0\n\tMOVD R0, ret+16(FP)\n\tRET\n"
	default:
		t.Skip("no assembly for " + runtime.GOARCH)
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":                            "module example.com/asm\n\ngo 1.25\n",
		"main.go":                           strings.Replace(strings.Replace(serverMain, "%s)", "\n\t\"example.com/asm/calc\"\n)", 1), "%s", "calc.Twice(4)", 1),
		"calc/calc.go":                      "package calc\n\n// Add is in add_" + runtime.GOARCH + ".s.\nfunc Add(a, b int) int\n\nfunc Twice(x int) int { return Add(x, x) }\n",
		"calc/add_" + runtime.GOARCH + ".s": asm,
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	RunEdits(t, s, []Edit{
		{Name: "caller of an assembly function",
			Saves: []Replace{{"calc/calc.go", "return Add(x, x)", "return Add(x, x) + 100"}},
			Want:  Patched, Check: func() bool { return s.Body("/") == "108\n" }},
	})
}

// TestRecover patches a function that panics: the panic must still reach
// the caller's recover. The patched copy has no defers, so its frame must
// not claim open-coded defer data (goloader once turned every absent
// funcdata entry into a present one, and the runtime then threw "missing
// deferreturn" while unwinding through it).
func TestRecover(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod": "module example.com/recover\n\ngo 1.25\n",
		"main.go": strings.Replace(strings.Replace(serverMain, "%s)", ")", 1), "%s", "safe(), loop(), returns()", 1) + `
func risky(n int) int {
	if n > 0 {
		panic(fmt.Sprintf("v1 %d", n))
	}
	return n
}

func safe() (s string) {
	defer func() {
		if r := recover(); r != nil {
			s = fmt.Sprint("recovered ", r)
		}
	}()
	risky(1)
	return "no panic"
}

// These two don't take the compiler's short way for defers.
func loop() (s string) {
	for range 1 {
		defer func() { s = fmt.Sprint("l1 ", recover()) }()
	}
	panic(1)
}

func returns() (s string) {
	defer func() { s = fmt.Sprint("r1 ", recover()) }()
	defer risky(0)
	defer risky(0)
` + strings.Repeat("\tif risky(0) > 0 {\n\t\treturn fmt.Sprint(1)\n\t}\n", 8) + `	panic(2)
}
`,
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	if got := s.Body("/"); got != "recovered v1 1 l1 1 r1 2\n" {
		t.Fatalf("before any patch: %q, want \"recovered v1 1 l1 1 r1 2\\n\"", got)
	}
	RunEdits(t, s, []Edit{
		{Name: "panic in a patched function",
			Saves: []Replace{{"main.go", `"v1 %d"`, `"v2 %d"`}},
			Want:  Patched, Check: func() bool { return s.Body("/") == "recovered v2 1 l1 1 r1 2\n" }},
		{Name: "defer in a loop",
			Saves: []Replace{{"main.go", `"l1 "`, `"l2 "`}, {"main.go", "panic(1)", "panic(3)"}},
			Want:  Patched, Check: func() bool { return s.Body("/") == "recovered v1 1 l2 3 r1 2\n" }},
		{Name: "many returns",
			Saves: []Replace{{"main.go", `"r1 "`, `"r2 "`}, {"main.go", "panic(2)", "panic(4)"}},
			Want:  Patched, Check: func() bool { return s.Body("/") == "recovered v1 1 l1 1 r2 4\n" }},
	})
}

// TestEarlyExit: a program that exits before its agent starts must not
// hang hgo, and hgo exits with the program's code.
func TestEarlyExit(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/early\n\ngo 1.25\n",
		"main.go": "package main\n\nimport \"os\"\n\nfunc main() { os.Exit(3) }\n",
	})
	c := exec.Command(hgo(t), "run", "-go", goBin(), ".")
	c.Dir, c.Env = dir, env()
	done := make(chan error, 1)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		ee, ok := err.(*exec.ExitError)
		if !ok || ee.ExitCode() != 3 {
			t.Errorf("hgo exited with %v, want exit status 3", err)
		}
	case <-time.After(3 * time.Minute):
		_ = c.Process.Kill()
		t.Fatal("hgo did not exit after the program did")
	}
}

// TestStripped: -ldflags -s would drop the symbol table patching needs; hgo
// keeps it.
func TestStripped(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/stripped\n\ngo 1.25\n",
		"main.go": strings.Replace(strings.Replace(serverMain, "%s)", ")", 1), "%s", `"v1"`, 1),
	})
	addr := freeAddr(t)
	s := StartFlags(t, dir, ".", addr, []string{"-ldflags", "-s -w"}, addr)
	RunEdits(t, s, []Edit{
		{Name: "handler",
			Saves: []Replace{{"main.go", `"v1"`, `"v2"`}},
			Want:  Patched, Check: func() bool { return s.Body("/") == "v2\n" }},
	})
}
