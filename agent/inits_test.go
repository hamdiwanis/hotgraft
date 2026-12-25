package agent

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

// adding returns the request for new variables, whose declarations are decls,
// and a Greet that returns value.
func adding(t *testing.T, value, decls string) proto.Request {
	t.Helper()
	withInits := func(src string) diff.Compilation {
		sources, inits, err := diff.Initializers(map[string][]byte{"/src/testprog.go": []byte(src)}, "")
		if err != nil {
			t.Fatal(err)
		}
		return diff.Compilation{File: compile(t, string(sources["/src/testprog.go"])), Inits: inits}
	}
	object := func(src string) diff.Object {
		obj, file, out := compileWith(t, src, diff.ReportFlags...)
		var r diff.Report
		_, _ = r.Write([]byte(out))
		captures, _ := r.Parse(map[string][]byte{file: []byte(src)})
		return diff.Object{File: obj, Captures: func() diff.Captures { return captures }}
	}
	// At the end, so that the closures in other initial values keep their
	// names: the process stays, and the next test begins with the first source.
	before, after := edited(t), edited(t, `return "hello " + name }`, "return "+value+" }")+"\n"+decls
	d, err := diff.Objects(object(before), object(after), progPkg)
	if err != nil {
		t.Fatal(err)
	}
	if !d.OnlyInit {
		t.Fatalf("needs a restart: %v", d.Warnings)
	}
	now := withInits(after)
	inits, err := diff.NewInits(withInits(before), now, progPkg, d)
	if err == nil {
		err = diff.CheckInits(nil, nil, progPkg, now, inits, map[string]*diff.Result{progPkg: d}, diff.Pointers{"=calls": false, "~names": false})
	}
	if err != nil {
		t.Fatal(err)
	}
	return proto.Request{Object: now.File, PkgPath: progPkg, Funcs: d.Changed, Closures: d.Closures, Inits: inits}
}

// New variables get their initial values from code.
func TestInits(t *testing.T) {
	large := "var initLarge = map[int]string{\n"
	for i := range 200 {
		large += fmt.Sprintf("\t%d: \"n%d\",\n", i, i)
	}
	count := testprog.Count()
	for _, tc := range []struct{ name, value, decls, want string }{
		{"map", `fmt.Sprint(len(initMap[name]), initMap[name][99])`, `var initMap = initTable()

func initTable() map[string][]*Box {
	m := map[string][]*Box{}
	for i := range 100 {
		m["x"] = append(m["x"], NewBox(i))
	}
	return m
}
`, "100 &{99}"},
		{"order", "fmt.Sprint(initA, initB, initErr)", `var initA = initB + len(initC)

var initB, initErr = Halve(initD)

var initC = make([]int, initB)

var initD = Small(3) == true && true

func Halve(b bool) (int, error) { if b { return 4, nil }; return 0, errors.New("odd") }
`, "8 4 <nil>"},
		{"closures", "initWrap(name)", `var initWrap = func(pre string) func(string) string {
	return func(s string) string { return pre + s }
}(string(make([]byte, 0)) + "pre ")
`, "pre x"},
		{"large map", "fmt.Sprint(len(initLarge), initLarge[7])", large + "}\n", "200n7"},
		{"generic", "fmt.Sprint(initSum)", "var initSum = Sum([]float64{1, 2.5})\n", "3.5"},
		{"reads a variable", "fmt.Sprint(initLen)", "var initLen = initCount(names)\n\nfunc initCount(l []string) int { return len(l) }\n", "3"},
		{"partly laid out", "fmt.Sprint(initConf.Port, initConf.Name, len(initList), *initList[1], initPtr == &initConf)", `var initPtr = &initConf

var initConf = &Config{Name: "conf", Port: port()}

var initList = []*Box{nil, NewBox(initConf.Port)}
`, "8080conf2 {8080} true"},
		{"no value", "fmt.Sprint(initSame, initNone, initI)", `var (
	initNone any
	initZero struct{ p *int }
	initSame = initNone == initZero
	initT    *initNil
	initI    fmt.Stringer = initT
)

type initNil struct{}

func (*initNil) String() string { return "none" }
`, "false <nil> none"},
		{"goroutine", "<-initC1", "var initC1 = initGo()\n\nfunc initGo() chan string {\n\tc := make(chan string)\n\tgo func() { for { c <- \"from it\" } }()\n\treturn c\n}\n", "from it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Cleanup(func() { apply(t, request(t, "Greet")) })
			req := adding(t, tc.value, tc.decls)
			apply(t, req)
			var garbage [][]byte
			for range 5 {
				if got := testprog.Greet("x"); got != tc.want {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
				// What only the new variable points to has to stay.
				runtime.GC()
				for i := range 1000 {
					garbage = append(garbage, make([]byte, i))
				}
				garbage = garbage[:0]
			}
			if resp := Apply(req); resp.OK || !resp.NeedsRestart || !strings.Contains(resp.Error, "but the program has it") {
				t.Errorf("once more: %+v", resp)
			}
		})
	}
	if n := testprog.Count(); n != count+1 {
		t.Errorf("Count was at %d and is at %d: the program's own variables were initialized again", count, n)
	}
}

// Code in an initial value has the position that it has in the source.
func TestInitsPosition(t *testing.T) {
	t.Cleanup(func() { apply(t, request(t, "Greet")) })
	const decls = `var initAt, initLine = func() (string, int) {
	_, file, line, _ := runtime.Caller(0) // here
	return file, line
}()
`
	line := 0
	for i, l := range strings.Split(edited(t)+"\n"+decls, "\n") {
		if strings.HasSuffix(l, "// here") {
			line = i + 1
		}
	}
	apply(t, adding(t, "fmt.Sprint(initAt, \":\", initLine)", decls))
	if got, want := filepath.Base(testprog.Greet("x")), fmt.Sprint("testprog.go:", line); got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// If an initial value fails, nothing is patched, and hgo is told to restart.
func TestInitsFail(t *testing.T) {
	limit := initLimit
	defer func() { initLimit = limit }()
	stderr := os.Stderr
	defer func() { os.Stderr = stderr }()
	var err error
	if os.Stderr, err = os.Open(os.DevNull); err != nil { // the panic's stack
		t.Fatal(err)
	}
	for i, tc := range []struct{ name, does, want string }{
		{"panic", `panic("no")`, "panicked (no)"},
		{"runtime error", "_ = []int{}[initFirst(5)]", "panicked (runtime error: index out of range [5] with length 0)"},
		{"Goexit", "runtime.Goexit()", "ended its goroutine"},
		{"blocks", "<-make(chan int)", "took longer than"},
	} {
		if tc.name == "blocks" {
			initLimit = 100 * time.Millisecond
		}
		decls := fmt.Sprintf("var initGood%d = initFirst(1)\n\nvar initBad%[1]d = initFail()\n\nfunc initFirst(n int) int { return n }\n\nfunc initFail() int {\n\t%s\n\treturn 1\n}\n", i, tc.does)
		if strings.Contains(tc.does, "panic(") {
			decls = strings.Replace(decls, "\n\treturn 1\n", "\n", 1)
		}
		resp := Apply(adding(t, fmt.Sprintf("fmt.Sprint(initGood%d, initBad%[1]d)", i), decls))
		if want := "new global set by init, which " + tc.want; resp.OK || !resp.NeedsRestart || !strings.HasPrefix(resp.Error, want) || !strings.HasSuffix(resp.Error, fmt.Sprintf("testprog.initBad%d", i)) {
			t.Errorf("%s: %q (restart: %v), want %q", tc.name, resp.Error, resp.NeedsRestart, want)
		}
		if got := testprog.Greet("x"); got != "hello x" {
			t.Errorf("%s: Greet returns %q", tc.name, got)
		}
	}
}

// A variable that an initial value reads must be as it is in the source.
func TestInitsReads(t *testing.T) {
	req := adding(t, "fmt.Sprint(initLen2)", "var initLen2 = initCount2(names)\n\nfunc initCount2(l []string) int { return len(l) }\n")
	back := testprog.Change("element")
	defer back()
	resp := Apply(req)
	if want := "testprog.names, which no longer has the value in the source: "; resp.OK || !resp.NeedsRestart || !strings.Contains(resp.Error, want) {
		t.Errorf("%+v, want %q", resp, want)
	}
	if got := testprog.Greet("x"); got != "hello x" {
		t.Errorf("Greet returns %q", got)
	}
}
