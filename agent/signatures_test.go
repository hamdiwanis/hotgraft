package agent

import (
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/testprog"
	"github.com/hamdiwanis/hotgraft/internal/testprog/app"
)

const price = progPkg + ".price"

// taxed is a request that gives price another parameter, or the one it had if
// tax is "".
func taxed(t *testing.T, tax string) proto.Request {
	t.Helper()
	var edits []string
	if tax != "" {
		edits = []string{
			"func price(n int) int { return n * 10 }", "func price(s string, n int, more ...int) int { return n*10 + len(s) + len(more) }",
			"return price(n) }\n\nfunc Stay", `return price("` + tax + `", n, 1, 2) }` + "\n\nfunc Stay",
			"a := price(n)", `a := price("` + tax + `", n)`,
			"return a + price(n)", `return a + price("` + tax + `", n)`,
			"res <- price(n)", `res <- price("` + tax + `", n)`,
		}
	}
	req := request(t, "price Total Stay tell", edits...)
	req.Closures = map[string]string{price: ""}
	req.Leave = map[string]string{progPkg + ".Total": price, progPkg + ".Stay": price, progPkg + ".tell": price}
	return req
}

func TestReplaceFunction(t *testing.T) {
	t.Cleanup(func() { apply(t, taxed(t, "")) })
	total := func(want int) {
		t.Helper()
		if got := testprog.Total(3); got != want {
			t.Fatalf("Total = %d, want %d", got, want)
		}
	}
	total(30)
	// Where a redirect would be. On arm64 the function has 12 bytes, and the
	// next one is patched here.
	start := func() []byte { return slices.Clone(unsafe.Slice((*byte)(unsafe.Pointer(hostSyms[price])), 8)) }
	apply(t, request(t, "Total")) // reads the symbols
	before := start()

	apply(t, taxed(t, "abc"))
	total(35)
	apply(t, taxed(t, "abcd"))
	total(36)
	if n := len(loadedFuncs[price]); n != 1 || !moved[price] {
		t.Errorf("%d copies have the name, want the newest", n)
	}

	// Its body alone.
	edit := taxed(t, "abcd").Object
	req := request(t, "price",
		"func price(n int) int { return n * 10 }", "func price(s string, n int, more ...int) int { return n*100 + len(s) + len(more) }",
		"return price(n) }\n\nfunc Stay", "return price(\"\", n) }\n\nfunc Stay", "a := price(n)", "a := price(\"\", n)",
		"return a + price(n)", "return a + price(\"\", n)", "res <- price(n)", "res <- price(\"\", n)")
	if req.Object == edit {
		t.Fatal("the same object")
	}
	apply(t, req)
	total(306)

	// A function that no patch used yet calls it: it gets the newest.
	req = request(t, "Greet",
		"func price(n int) int { return n * 10 }", "func price(s string, n int, more ...int) int { return 0 }",
		"return price(n) }\n\nfunc Stay", "return price(\"\", n) }\n\nfunc Stay", "a := price(n)", "a := price(\"\", n)",
		"return a + price(n)", "return a + price(\"\", n)", "res <- price(n)", "res <- price(\"\", n)",
		`return "hello " + name`, `return fmt.Sprint(name, price(name, 7))`)
	apply(t, req)
	if got := testprog.Greet("x"); got != "x701" {
		t.Errorf("Greet = %q, want x701", got)
	}
	apply(t, request(t, "Greet"))

	// Back to what it was: the code in the binary has nothing to do with it.
	apply(t, taxed(t, ""))
	total(30)
	if got := start(); !slices.Equal(got, before) {
		t.Errorf("the function in the binary was changed: %x, was %x", got, before)
	}
}

// The function and its callers can be in several packages.
func TestReplacePackages(t *testing.T) {
	const get = libPkg + ".Get"
	version := func(params, args, result string) proto.Request {
		s := newSave(t).edit(libPkg, "Get Unchanged", `Get() string { return Name }`, "Get("+params+") string { return "+result+" }", `"lib " + Get()`, `"lib " + Get(`+args+")")
		s.edit(appPkg, "Use", "lib.Get()", "lib.Get("+args+")")
		s.req.Packages[0].Closures = map[string]string{get: ""}
		s.req.Leave = map[string]string{libPkg + ".Unchanged": get, appPkg + ".Use": get}
		return s.req
	}
	t.Cleanup(func() { apply(t, version("", "", "Name")) })
	for _, tc := range [][4]string{
		{"n int, s string", `3, "x"`, "Name + s[:n-2]", "onex"},
		{"s, sep string", `"y", "-"`, "Name + sep + s", "one-y"},
		{"", "", "Name", "one"},
	} {
		apply(t, version(tc[0], tc[1], tc[2]))
		if a, b := app.Use(), app.Old(); a != tc[3] || b != "lib "+tc[3] {
			t.Errorf("Get(%s): got %q and %q, want %q", tc[0], a, b, tc[3])
		}
	}
}

// A call that is under way finishes in the old code, and the patch waits for
// it. If it takes too long, the program has to restart.
func TestReplaceLeave(t *testing.T) {
	t.Cleanup(func() { apply(t, taxed(t, "")) })
	in, on, res := make(chan bool), make(chan bool), make(chan int, 1)
	stay := func() { res <- testprog.Stay(3, in, on) }

	go stay()
	<-in
	time.AfterFunc(patience/5, func() { on <- true })
	apply(t, taxed(t, "abc"))
	if got := <-res; got != 60 {
		t.Errorf("the call under way returned %d, want 60", got)
	}
	go stay()
	<-in
	time.AfterFunc(patience/5, func() { on <- true })
	apply(t, taxed(t, "ab"))
	if got := <-res; got != 66 {
		t.Errorf("the next call under way returned %d, want 66", got)
	}

	go stay()
	<-in
	t0 := time.Now()
	resp := Apply(taxed(t, "a"))
	if took := time.Since(t0); resp.OK || !resp.NeedsRestart || resp.Running != progPkg+".Stay" || took < patience {
		t.Errorf("after %v: %+v, want a restart because of Stay", took, resp)
	}
	on <- true
	<-res
}

// So does a goroutine that was started and has not run yet.
func TestReplaceNotStarted(t *testing.T) {
	apply(t, request(t, "Total")) // reads the symbols
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	defer func(d time.Duration) { patience = d }(patience)
	patience = 0
	wrapper, res := progPkg+".Tell.gowrap1", make(chan int, 1)
	copies := copiesOf(slices.Values([]string{wrapper}))
	if len(copies) != 1 {
		t.Fatalf("%s is not there: %v", wrapper, slices.Collect(maps.Values(copies)))
	}
	testprog.Tell(3, res)
	f := left(copies)
	for range 20 {
		if f == wrapper || len(res) == 0 {
			break
		}
		// It ran before the look: the scheduler took this goroutine's turn.
		<-res
		testprog.Tell(3, res)
		f = left(copies)
	}
	if f != wrapper {
		t.Errorf("left %q, want %s", f, wrapper)
	}
	if got := <-res; got != 30 {
		t.Errorf("got %d", got)
	}
	patience = time.Minute
	if f := left(copies); f != "" {
		t.Errorf("%s was not left", f)
	}
}

// Which functions run on with their old code, and nowhere with the new one.
func TestStill(t *testing.T) {
	stay := progPkg + ".Stay"
	begin := func() (end func()) {
		in, on, res := make(chan bool), make(chan bool), make(chan int, 1)
		go func() { res <- testprog.Stay(3, in, on) }()
		<-in
		return func() { on <- true; <-res }
	}
	check := func(when string, want ...string) {
		t.Helper()
		// This test is in Run, which was never patched.
		resp := Apply(proto.Request{Still: []string{stay, "testing.(*T).Run", "main.gone"}})
		if !resp.OK || !slices.Equal(resp.Still, want) {
			t.Errorf("%s: %+v, want %q", when, resp, want)
		}
	}
	version := func(add string) { apply(t, request(t, "Stay", "return a + price(n)", "return a + price(n)"+add)) }
	t.Cleanup(func() { version("") })

	first := begin()
	version(" + 1")
	check("patched under way", stay)
	version(" + 2")
	check("patched again", stay)
	second := begin()
	check("called again")
	second()
	check("the old one runs on", stay)
	first()
	check("no one is in it")
}

// TestFrames asks where the main goroutine is: it waits for the tests to end.
func TestFrames(t *testing.T) {
	stay := progPkg + ".Stay"
	req := request(t, "Stay")
	req.Main = true
	resp := Apply(req)
	var names []string
	for _, f := range resp.Main {
		names = append(names, f.Func)
		entry := hostSyms[f.Func]
		if f.Old || entry == 0 || f.Offset <= 0 || runtime.FuncForPC(entry+uintptr(f.Offset)).Entry() != entry {
			t.Errorf("%+v, entry %#x", f, entry)
		}
	}
	if !resp.OK || len(names) < 2 || names[len(names)-1] != "main.main" || !slices.Contains(names, "testing.(*M).Run") {
		t.Errorf("main is in %q (%s)", names, resp.Error)
	}
	if resp := Apply(request(t, "Stay")); !resp.OK || resp.Main != nil {
		t.Errorf("not asked for: %+v", resp)
	}

	// Behind a preemption, the PC is not where a call returns to.
	loaded := loadedFuncs[stay]
	old, newest := hostSyms[stay], loaded[len(loaded)-1]
	got := frames([]uintptr{newest, hostSyms["runtime.asyncPreempt"] + 1, old + 9, loaded[0] + 9})
	want := []proto.Frame{{Func: stay}, {Func: stay, Offset: 9, Old: true}, {Func: stay, Offset: 8, Old: true}}
	if !slices.Equal(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	if got := frames([]uintptr{newest, 1}); got != nil {
		t.Errorf("a PC that is in no function: %+v", got)
	}
}

// Under load no call gets the arguments of the other version.
func TestReplaceBusy(t *testing.T) {
	t.Cleanup(func() { apply(t, taxed(t, "")) })
	stop, bad := make(chan bool), make(chan int, 100)
	for range 4 {
		go func() {
			res := make(chan int, 1)
			for n := 0; ; n++ {
				select {
				case <-stop:
					return
				default:
				}
				got := testprog.Total(n % 100)
				if got -= n % 100 * 10; got < 0 || got > 10 {
					bad <- got
				}
				testprog.Tell(n%100, res)
				if got := <-res - n%100*10; got < 0 || got > 10 {
					bad <- got
				}
			}
		}()
	}
	for n := range 20 {
		apply(t, taxed(t, strings.Repeat("x", n%4)))
	}
	close(stop)
	select {
	case got := <-bad:
		t.Errorf("off by %d", got)
	default:
	}
}
