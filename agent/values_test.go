package agent

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/testprog"
	"github.com/hamdiwanis/hotgraft/internal/testprog/app"
	"github.com/hamdiwanis/hotgraft/internal/testprog/lib"
)

// lastSaved is the object with the initial values that testprog's variables
// have now.
var lastSaved string

// varsRequest returns the request that hgo would make for an edited testprog.
func varsRequest(t *testing.T, edits ...string) proto.Request {
	t.Helper()
	if lastSaved == "" {
		lastSaved = keep(t, request(t, "").Object)
	}
	return between(t, lastSaved, request(t, "", edits...).Object, nil)
}

// between returns the request for the change from one object to another.
func between(t *testing.T, before, after string, replaced *diff.Replaced) proto.Request {
	t.Helper()
	d, err := diff.Objects(diff.Object{File: before}, diff.Object{File: after, Replaced: replaced}, progPkg)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Warnings) > 0 {
		t.Fatalf("needs a restart: %v", d.Warnings)
	}
	req := proto.Request{Object: after, PkgPath: progPkg, Funcs: d.Changed, Closures: d.Closures}
	for _, v := range d.Values {
		req.Values = append(req.Values, v.Value)
		req.PatchedVars = append(req.PatchedVars, v.Name)
	}
	return req
}

// objects is a folder that TestMain removes.
var objects = sync.OnceValue(func() string {
	dir, err := os.MkdirTemp("", "agent-test-")
	if err != nil {
		panic(err)
	}
	return dir
})

// keep copies an object to where it outlives the test.
func keep(t *testing.T, object string) string {
	t.Helper()
	b, err := os.ReadFile(object)
	if err != nil {
		t.Fatal(err)
	}
	f := filepath.Join(objects(), fmt.Sprintf("%x.o", sha256.Sum256(b)))
	if err := os.WriteFile(f, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func saveVars(t *testing.T, edits ...string) {
	t.Helper()
	req := varsRequest(t, edits...)
	apply(t, req)
	lastSaved = keep(t, req.Object)
}

const varsBefore = "10 0.5 0 hello [a b c] [1 2 3] 1 bytes config:3:[]:<nil>: [x:1:[t]:5:(in:0:[]:<nil>:)truefalsefalse4 y:0:[]:str:falsefalsetrue]"

// Variables get their new initial values, with what those point to, again and
// again, and together with functions.
func TestValues(t *testing.T) {
	if got := testprog.Vars(); got != varsBefore {
		t.Fatalf("before: %s", got)
	}
	defer func() {
		saveVars(t)
		if got := testprog.Vars(); got != varsBefore {
			t.Errorf("after the original again: %s", got)
		}
	}()
	in := func(old, new string) string { return strings.Replace(varsBefore, old, new, 1) }
	for _, tc := range []struct{ name, old, new, want string }{
		{"number", "limit  = 10", "limit = 20", in("10 ", "20 ")},
		{"again", "limit  = 10", "limit = 30", in("10 ", "30 ")},
		{"to zero", "limit  = 10", "limit = 0", in("10 ", "0 ")},
		{"from zero", "unset  int", "unset = 4", in(" 0 ", " 4 ")},
		{"back to zero", "unset  int", "unset int", varsBefore},
		{"float", "ratio  = 0.5", "ratio = 0.25", in("0.5", "0.25")},
		{"string", `title  = "hello"`, `title = "hello, world"`, in("hello", "hello, world")},
		{"other string", `title  = "hello"`, `title = "HELLO, WORLD"`, in("hello", "HELLO, WORLD")},
		{"shorter string", `title  = "hello"`, `title = "hi"`, in("hello", "hi")},
		{"no string", `title  = "hello"`, `title = ""`, in("hello", "")},
		{"some string", `title  = "hello"`, `title = "x"`, in("hello", "x")},
		{"longer slice", `"a", "b", "c"`, `"a", "b", "c", "d"`, in("a b c", "a b c d")},
		{"shorter slice", `"a", "b", "c"`, `"c"`, in("a b c", "c")},
		{"empty slice", `[]string{"a", "b", "c"}`, `[]string{}`, in("a b c", "")},
		{"nil slice", `[]string{"a", "b", "c"}`, `[]string(nil)`, in("a b c", "")},
		{"slice", `"a", "b", "c"`, `"C", "B", "A"`, in("a b c", "C B A")},
		{"array", "[3]int{1, 2, 3}", "[3]int{7, 8, 9}", in("[1 2 3] 1", "[7 8 9] 7")},
		{"pointer", "&grid[0]", "&grid[1]", in("[1 2 3] 1", "[1 2 3] 2")},
		{"bytes", `[]byte("bytes")`, `[]byte("octets")`, in("bytes", "octets")},
		{"struct", `Name: "config", Max: 3`, `Name: "c", Tags: []string{"n"}`, in("config:3:[]", "c:0:[n]")},
		{"nested string", `Name: "in"`, `Name: "inner", Any: Square{3}`, in("in:0:[]:<nil>", "inner:0:[]:{3}")},
		{"nested slice", `[]string{"t"}`, `[]string{"t", "u"}`, in("[t]", "[t u]")},
		{"interface", "Any: 5", "Any: 5.5", in("5:(", "5.5:(")},
		{"interface with methods", "Shape: Square{2}", "Shape: &Square{3}", in("4 y", "9 y")},
		{"function", "Check: Small", "Check: func(n int) bool { return n == 6 }", in("truefalsefalse4", "falsetruefalse4")},
		{"new function", "Check: Small", "Check: Large", in("truefalsefalse4", "falsetruetrue4")},
		{"closure", "n > 7", "n > 5", in("str:falsefalsetrue", "str:falsetruetrue")},
		{"more rows", "rules  = []Rule{", "rules = []Rule{\n{Name: \"new\", Check: func(n int) bool { return n == 1 }},", in("[x:1", "[new:0:[]:<nil>:truefalsefalse x:1")},
		{"less rows", `{Name: "y", Check: func(n int) bool { return n > 7 }, Any: "str"},`, "", in(" y:0:[]:str:falsefalsetrue", "")},
	} {
		edits := []string{tc.old, tc.new}
		if tc.name == "new function" {
			edits = append(edits, "func Small(", "func Large(n int) bool { return n > 5 }\n\nfunc Small(")
		}
		saveVars(t, edits...)
		runtime.GC()
		if got := testprog.Vars(); got != tc.want {
			t.Fatalf("%s:\n got %s\nwant %s", tc.name, got, tc.want)
		}
	}

	// With a function, and with one that was patched before.
	saveVars(t, "limit  = 10", "limit = 12", `" ", ratio`, `" and ", ratio`)
	if got, want := testprog.Vars(), in("10 ", "12 and "); got != want {
		t.Errorf("with a function:\n got %s\nwant %s", got, want)
	}
	saveVars(t, "limit  = 10", "limit = 13", `" ", ratio`, `" and ", ratio`)
	if got, want := testprog.Vars(), in("10 ", "13 and "); got != want {
		t.Errorf("the variable alone:\n got %s\nwant %s", got, want)
	}
	// A new variable, and then another value for it.
	saveVars(t, "return s\n}\n\n// Vars", "return s\n}\n\nvar added = []string{\"new\"}\n\n// Vars", "fmt.Sprint(limit,", "fmt.Sprint(added, limit,")
	saveVars(t, "return s\n}\n\n// Vars", "return s\n}\n\nvar added = []string{\"newer\"}\n\n// Vars", "fmt.Sprint(limit,", "fmt.Sprint(added, limit,")
	if got, want := testprog.Vars(), "[newer] "+varsBefore; got != want {
		t.Errorf("a variable that a patch added:\n got %s\nwant %s", got, want)
	}
	saveVars(t)
}

// A value can be the first of its type in an interface. The linker left the
// type's methods out.
func TestValuesMethods(t *testing.T) {
	if g := testprog.NewParcel().Weight.Grams; g != 1 {
		t.Fatal(g)
	}
	saveVars(t, "Any: 5", "Any: Weight{7}")
	if got, want := testprog.Vars(), strings.Replace(varsBefore, ":5:(", ":7g:(", 1); got != want {
		t.Errorf("got %s\nwant %s", got, want)
	}
	saveVars(t, "Any: 5", "Any: &Weight{8}")
	if got, want := testprog.Vars(), strings.Replace(varsBefore, ":5:(", ":8g:(", 1); got != want {
		t.Errorf("a pointer: got %s\nwant %s", got, want)
	}
	saveVars(t)
}

// A variable that the program changed stays as it is, and so does everything
// else of the save.
func TestValuesChanged(t *testing.T) {
	edits := map[string][]string{
		"limit":   {"limit  = 10", "limit = 20"},
		"names":   {`"a", "b", "c"`, `"a", "b", "c", "d"`},
		"rules":   {`Name: "in"`, `Name: "inner"`},
		"rules's": {`Name: "y"`, `Name: "why"`},
	}
	var more []string
	for _, round := range []string{"the program's own value", "a value of an earlier patch"} {
		for what, edit := range map[string]string{"limit": "limit", "element": "names", "append": "names", "shorter": "names", "copy": "names",
			"nested element": "rules's", "nested pointer": "rules", "pointee": "rules's", "function": "rules", "interface": "rules", "nil": "rules"} {
			before := testprog.Vars()
			all := []string{`" ", ratio`, `" and ", ratio`, edits[edit][0], edits[edit][1]}
			for i := 0; i < len(more); i += 2 {
				if more[i] != edits[edit][0] {
					all = append(all, more[i], more[i+1])
				}
			}
			req := varsRequest(t, all...)
			if len(req.Values) != 1 || len(req.Funcs) != 1 {
				t.Fatalf("%s: patches %d values and %v", what, len(req.Values), req.Funcs)
			}
			was := maps.Clone(given)
			back := testprog.Change(what)
			changed := testprog.Vars()
			resp := Apply(req)
			if resp.OK || !resp.NeedsRestart || !strings.Contains(resp.Error, "the program had changed the variable: ") {
				t.Errorf("%s, %s: got %+v", what, round, resp)
			}
			if got := testprog.Vars(); got != changed {
				t.Errorf("%s, %s:\n got %s\nwant %s", what, round, got, changed)
			}
			back()
			// The program would restart now. Here it goes on.
			if got := testprog.Vars(); got != before {
				t.Fatalf("%s: %s", what, got)
			}
			given = was
		}
		// The same with values that are in a module.
		more = []string{"limit  = 10", "limit = 11", `"a", "b", "c"`, `"A", "b", "c"`, `Name: "in"`, `Name: "In"`, `Name: "y"`, `Name: "Y"`}
		saveVars(t, more...)
	}
	saveVars(t)
}

// Values of patches can hold pointers to the heap, like those of the binary.
func TestValuesHeap(t *testing.T) {
	saveVars(t, `"a", "b", "c"`, `"a", "b", "C"`, `Name: "in"`, `Name: "In"`)
	ok := testprog.Heap()
	var junk [][]byte
	for i := range 20 {
		runtime.GC()
		for range 1000 {
			junk = append(junk, bytes.Repeat([]byte{byte(i)}, 100))
		}
		junk = junk[:0]
	}
	if !ok() {
		t.Error("the garbage collector freed what a value of a patch pointed to")
	}
	saveVars(t)
}

// Goroutines read variables in a loop while those get new values, and the
// garbage collector runs. They must see one value or another.
func TestValuesTorn(t *testing.T) {
	const word, list = `word = "b"`, "lens = []int{1}"
	var objs []string
	for _, n := range []int{1, 20, 3, 7, 25} {
		w := strings.Repeat(string(rune('a'+n)), n)
		l := strings.TrimSuffix(strings.Repeat(fmt.Sprint(n, ","), n), ",")
		objs = append(objs, keep(t, request(t, "", word, fmt.Sprintf("word = %q", w), list, "lens = []int{"+l+"}").Object))
	}
	saveVars(t) // the first of them is the original

	var stop atomic.Bool
	var wg sync.WaitGroup
	torn := make(chan string, 10)
	for range 2 {
		wg.Go(func() {
			for !stop.Load() {
				if s := testprog.Torn(2000); s != "" {
					torn <- s
					return
				}
				testprog.Spin(4000)
			}
		})
	}
	wg.Go(func() {
		for !stop.Load() {
			runtime.GC()
		}
	})
	rounds := 200
	if testing.Short() {
		rounds = 50
	}
	at, set := 0, 0
	for i := range rounds {
		next := (at + 1 + i%(len(objs)-1)) % len(objs)
		req := between(t, objs[at], objs[next], nil)
		if len(req.Values) != 2 {
			t.Fatalf("%d values", len(req.Values))
		}
		was := maps.Clone(given)
		resp := Apply(req)
		switch {
		case resp.OK:
			at = next
			set++
		case strings.Contains(resp.Error, "was using the variable all the time"):
			given = was // nothing was written
		default:
			t.Fatal(resp.Error)
		}
		if len(torn) > 0 {
			break
		}
	}
	stop.Store(true)
	wg.Wait()
	select {
	case s := <-torn:
		t.Errorf("got half of a variable: %s", s)
	default:
	}
	t.Logf("%d of %d patches set the variables", set, rounds)
	if set < rounds*9/10 {
		t.Errorf("only %d of %d patches set the variables", set, rounds)
	}
	lastSaved = objs[at]
	saveVars(t)
}

// An object that a variable has a pointer to is changed where it is: code that
// copied the pointer goes on with the same object.
func TestValuesPointer(t *testing.T) {
	show, change := testprog.TakeConf()
	both := func(what, want string) {
		t.Helper()
		runtime.GC()
		if got := show(); got != want+" "+want {
			t.Errorf("%s: got %s, want %s twice", what, got, want)
		}
	}
	const all, tags, deep, box = `Name: "conf", Max: 1`, `[]string{"c"}`, `Name: "deep"`, `&Box2{3}`
	both("before", "conf1 [c]deep0 3")
	for i := range 3 {
		saveVars(t, all, `Name: "config", Max: 2`, tags, `[]string{"d", "e"}`)
		both("object", "config2 [d e]deep0 3")
		saveVars(t, all, `Name: "config", Max: 3`, tags, `[]string{"d", "e", "f"}`, deep, `Name: "deeper", Max: 5`, box, "&Box2{4}")
		both("all of them", "config3 [d e f]deeper5 4")
		saveVars(t, all, `Name: "config", Max: 3`, tags, `[]string{"d", "e", "f"}`, deep, `Name: "deeper", Max: 6`, box, "&Box2{4}")
		both("the last", "config3 [d e f]deeper6 4")
		saveVars(t, all, `Name: "conf", Max: 3`, tags, `[]string{"d", "e", "f"}`, deep, `Name: "deep", Max: 5`, box, "&Box2{4}")
		change(1)
		both("changed by the program", "conf4 [d e f]deep6 5")
		resp := Apply(varsRequest(t))
		if resp.OK || !strings.Contains(resp.Error, "the program had changed the variable: ") {
			t.Fatalf("round %d: set although the program changed it: %+v", i, resp)
		}
		both("still", "conf4 [d e f]deep6 5")
		change(-1)
		saveVars(t)
		both("after the original again", "conf1 [c]deep0 3")
	}

	// A slice that does not change keeps its array, though the rest changes.
	list := testprog.ConfTags()
	saveVars(t, all, `Name: "conf", Max: 2`)
	list[0] = "C"
	both("a slice that code has copied", "conf2 [C]deep0 3")
	list[0] = "c"
	saveVars(t)
	if now := testprog.ConfTags(); &now[0] != &list[0] {
		t.Error("the slice has another array")
	}
}

// numbers returns the request for a save of two packages, which makes all
// numbers n. before has the packages' objects as they run.
func numbers(t *testing.T, before map[string]string, n int) *save {
	t.Helper()
	s := newSave(t).edit(libPkg, "", "Limit = 1", fmt.Sprint("Limit = ", n)).
		edit(appPkg, "", "level = 1", fmt.Sprint("level = ", n), "return 1, lib", fmt.Sprintf("return %d, lib", n))
	for i := range s.req.Packages {
		p := &s.req.Packages[i]
		if before[p.PkgPath] == "" {
			continue
		}
		d, err := diff.Objects(diff.Object{File: before[p.PkgPath]}, diff.Object{File: p.Object}, p.PkgPath)
		if err != nil || len(d.Warnings) > 0 {
			t.Fatal(err, d.Warnings)
		}
		p.Funcs = d.Changed
		for _, v := range d.Values {
			p.Values = append(p.Values, v.Value)
			s.req.PatchedVars = append(s.req.PatchedVars, v.Name)
		}
	}
	return s
}

func threeOf(n int) string { return fmt.Sprint(n, n, n) }

// Variables of several packages are set with the functions, or nothing is.
func TestValuesPackages(t *testing.T) {
	are := func(what string, want string) {
		t.Helper()
		if got := fmt.Sprint(app.Numbers()); got != want {
			t.Errorf("%s: got %s, want %s", what, got, want)
		}
	}
	now := numbers(t, nil, 1).objects
	first := now
	are("before", threeOf(1))
	for n := 2; n < 5; n++ {
		s := numbers(t, now, n)
		if got := s.req.Packages; len(got[0].Values) != 1 || len(got[1].Values) != 1 || len(got[0].Funcs) != 0 || len(got[1].Funcs) != 1 {
			t.Fatalf("the save has %+v", got)
		}
		apply(t, s.req)
		are("patched", threeOf(n))
		now = s.objects

		// The program changed one of them.
		app.SetLevel(7)
		resp := Apply(numbers(t, now, 9).req)
		if want := "the program had changed the variable: " + appPkg + ".level"; resp.OK || !resp.NeedsRestart || !strings.HasSuffix(resp.Error, want) {
			t.Errorf("got %+v, want %q", resp, want)
		}
		are("one changed by the program", fmt.Sprint(n, n, 7))
		app.SetLevel(n)

		// The functions can't be redirected, which is found out last.
		s, addr := numbers(t, now, 9), hostSyms[appPkg+".Pairs"]
		s.req.Packages[1].Funcs = append(s.req.Packages[1].Funcs, appPkg+".Pairs")
		hostSyms[appPkg+".Pairs"]++
		resp = Apply(s.req)
		hostSyms[appPkg+".Pairs"] = addr
		if resp.OK || resp.NeedsRestart || !strings.Contains(resp.Error, "not a function entry") {
			t.Errorf("got %+v", resp)
		}
		are("a failed redirect", threeOf(n))
	}
	apply(t, numbers(t, now, 1).req)
	are("the original again", threeOf(1))
	if d, err := diff.Objects(diff.Object{File: first[appPkg]}, diff.Object{File: numbers(t, nil, 1).objects[appPkg]}, appPkg); err != nil || !d.Nothing() {
		t.Errorf("%+v, %v", d, err)
	}
}

// Code and variables change in one moment: a function that has read either
// from before the patch has not read anything from after it.
func TestValuesAtOnce(t *testing.T) {
	var stop atomic.Bool
	var wg sync.WaitGroup
	mixed := make(chan string, 10)
	for range max(2, runtime.GOMAXPROCS(0)) {
		wg.Go(func() {
			for i := 0; !stop.Load(); i++ {
				if a, b, c := app.Numbers(); a != b || b != c {
					mixed <- fmt.Sprint(a, b, c)
					return
				}
				if i%1000 == 0 {
					testprog.Spin(20000) // or one is always in the function
				}
			}
		})
	}
	now := numbers(t, nil, 1).objects
	for i := range 30 {
		s := numbers(t, now, 2+i%3)
		if i == 29 {
			s = numbers(t, now, 1)
		}
		apply(t, s.req)
		now = s.objects
	}
	stop.Store(true)
	wg.Wait()
	if len(mixed) > 0 {
		t.Errorf("a function got old and new numbers: %s", <-mixed)
	}
}

// A function whose signature changes stays behind without a jump, for the calls
// under way. None may get there once the variables are set: here it uses an
// element that the new value does not have.
func TestValuesReplaced(t *testing.T) {
	replaced := func(edits ...string) proto.Request {
		t.Helper()
		req := between(t, lastSaved, request(t, "", edits...).Object, &diff.Replaced{Funcs: map[string]string{price: price}})
		req.Funcs = append(req.Funcs, price)
		req.Closures[price] = ""
		req.Leave = map[string]string{progPkg + ".Total": price, progPkg + ".Stay": price, progPkg + ".tell": price}
		return req
	}
	done := func(req proto.Request) { t.Helper(); apply(t, req); lastSaved = keep(t, req.Object) }
	saveVars(t, "return n * 10 }", "return n*10 + len(names[2]) }")
	in, on, res := make(chan bool), make(chan bool), make(chan int, 1)
	stay := func() { res <- testprog.Stay(3, in, on) }

	shorter := replaced(
		`"a", "b", "c"`, `"abc"`, "limit  = 10", "limit = 20", "Any: 5", "Any: price", `return "hello " + name`,
		`return fmt.Sprint(rules[0].Any.(func(string, int, ...int) int)(name, 1))`,
		"func price(n int) int { return n * 10 }", "func price(s string, n int, more ...int) int { return n*10 + len(s) + 100*len(names) }",
		"return price(n) }\n\nfunc Stay", "return price(\"ab\", n) }\n\nfunc Stay", "a := price(n)", "a := price(\"ab\", n)",
		"return a + price(n)", "return a + price(\"ab\", n)", "res <- price(n)", "res <- price(\"ab\", n)")
	if n := len(shorter.Values); n != 3 {
		t.Fatalf("%d values, want 3", n)
	}

	// The call does not end: nothing was changed, so it goes on as before.
	go stay()
	<-in
	resp := Apply(shorter)
	if resp.OK || !resp.NeedsRestart || resp.Running != progPkg+".Stay" || resp.Values != 0 {
		t.Errorf("while a caller runs: %+v", resp)
	}
	if got, n := testprog.Vars(), testprog.Total(3); got != varsBefore || n != 31 {
		t.Errorf("after the refused patch: %s, %d", got, n)
	}
	on <- true
	if n := <-res; n != 62 {
		t.Errorf("the call under way returned %d, want 62", n)
	}

	// It ends a moment later: the patch waits for that.
	go stay()
	<-in
	time.AfterFunc(patience/5, func() { on <- true })
	done(shorter)
	if n := <-res; n != 62 {
		t.Errorf("the call under way returned %d, want 62", n)
	}
	if got := testprog.Vars(); !strings.HasPrefix(got, "20 ") || !strings.Contains(got, " [abc] ") {
		t.Errorf("the variables: %s", got)
	}
	// The value has the new function, and not the one of the binary.
	if n, s := testprog.Total(3), testprog.Greet("xyz"); n != 132 || s != "113" {
		t.Errorf("after the patch: %d, %s, want 132, 113", n, s)
	}

	done(replaced())
	if got, n := testprog.Vars(), testprog.Total(3); got != varsBefore || n != 30 {
		t.Errorf("put back: %s, %d", got, n)
	}
}

// The init of a new package runs before the variables are set. If it uses one,
// the program restarts.
func TestValuesInit(t *testing.T) {
	now := numbers(t, nil, 1).objects
	for _, tc := range []struct{ name, value, restart string }{
		{"limit", "lib.Limit", libPkg + ".Limit"},
		{"none", "len(lib.Name)", ""},
	} {
		s := numbers(t, now, 2)
		pkg := "example.com/values/" + tc.name
		obj := s.compile(pkg, "package fresh\n\nimport \""+libPkg+"\"\n\nvar Value = func() int { return "+tc.value+" }()\n")
		s.edit(appPkg, "Pairs", "import \"", "import fresh \""+pkg+"\"\nimport \"", "len(lib.Pair(1))", "fresh.Value")
		with := s.req.Packages[2]
		s.req.Packages = append(s.req.Packages[:1:1], with)
		s.req.Archives = []proto.Archive{{Path: obj, PkgPath: pkg}}
		before := lib.Limit
		resp := Apply(s.req)
		if tc.restart != "" {
			if resp.OK || !resp.NeedsRestart || !strings.HasSuffix(resp.Error, ": "+tc.restart) || lib.Limit != before {
				t.Errorf("%s: got %+v and %d, want a restart for %s", tc.name, resp, lib.Limit, tc.restart)
			}
			continue
		}
		if !resp.OK || lib.Limit != 2 || app.Pairs() != 3 {
			t.Errorf("%s: got %d and %d, want 2 and 3: %+v", tc.name, lib.Limit, app.Pairs(), resp)
		}
	}
	apply(t, newSave(t).edit(libPkg, "").edit(appPkg, "Pairs").req)
	s := numbers(t, numbers(t, nil, 2).objects, 1)
	s.req.Packages = s.req.Packages[:1] // app has the original
	apply(t, s.req)
	if got := fmt.Sprint(app.Numbers()); got != threeOf(1) || app.Pairs() != 2 {
		t.Errorf("the original again: %s, %d", got, app.Pairs())
	}
}
