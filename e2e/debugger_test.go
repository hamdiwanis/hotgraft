//go:build e2e

package e2e

import (
	"bufio"
	"encoding/json"
	"net/rpc"
	"net/rpc/jsonrpc"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const debugApp = `package main

import (
	"fmt"
	"net/http"
	"os"
	"reflect"
	"strconv"
)

// small has a frame but no stack check.
//
//go:noinline
func small(k int) int {
	arr := [3]int{1, 2, 3}
	return arr[k%3] + 10
}

//go:noinline
func greet() string { return "v1 " + strconv.Itoa(small(0)) }

func handle(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, greet()) }

func ping(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, reflect.ValueOf(greet).Pointer()) }

func main() {
	http.HandleFunc("/", ping)
	http.HandleFunc("/greet", handle)
	http.ListenAndServe(os.Args[1], nil)
}
`

// delve drives a dlv that is attached to a program.
type delve struct {
	t       *testing.T
	c       *rpc.Client
	running chan error // gets the result of the last cont
}

type delveBreakpoint struct {
	ID           int    `json:"id"`
	Addr         uint64 `json:"addr"`
	FunctionName string `json:"functionName,omitempty"`
}

func attach(t *testing.T, pid int) *delve {
	t.Helper()
	dlv, err := exec.LookPath("dlv")
	if err != nil {
		t.Skip("needs dlv (github.com/go-delve/delve)")
	}
	c := exec.Command(dlv, "attach", strconv.Itoa(pid), "--headless", "--api-version=2", "--listen=127.0.0.1:0")
	out, err := c.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	c.Stderr = c.Stdout
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = c.Process.Kill()
		_ = c.Wait()
	})
	var log strings.Builder
	for sc := bufio.NewScanner(out); sc.Scan(); {
		log.WriteString(sc.Text() + "\n")
		if _, addr, ok := strings.Cut(sc.Text(), "listening at: "); ok {
			client, err := jsonrpc.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			return &delve{t: t, c: client}
		}
	}
	t.Skipf("dlv can't attach here:\n%s", log.String())
	return nil
}

func (d *delve) call(method string, arg, reply any) {
	d.t.Helper()
	if err := d.c.Call("RPCServer."+method, arg, reply); err != nil {
		d.t.Fatalf("dlv %s: %v", method, err)
	}
}

func (d *delve) set(b delveBreakpoint) int {
	d.t.Helper()
	var reply struct{ Breakpoint delveBreakpoint }
	d.call("CreateBreakpoint", map[string]any{"Breakpoint": b}, &reply)
	return reply.Breakpoint.ID
}

func (d *delve) clear(id int) {
	d.t.Helper()
	d.call("ClearBreakpoint", map[string]any{"Id": id}, &struct{}{})
}

// cont lets the program go on until a breakpoint, or halt.
func (d *delve) cont() {
	done := make(chan error, 1)
	d.running = done
	go func() { done <- d.c.Call("RPCServer.Command", map[string]any{"name": "continue"}, &struct{}{}) }()
}

func (d *delve) stopped() {
	d.t.Helper()
	select {
	case err := <-d.running:
		if err != nil {
			d.t.Fatalf("dlv continue: %v", err)
		}
	case <-time.After(30 * time.Second):
		d.t.Fatal("the program did not stop")
	}
}

// halt stops the program. Delve misses a halt that comes while it is about to
// let the program go on, so it is repeated.
func (d *delve) halt() {
	d.t.Helper()
	for range 30 {
		d.call("Command", map[string]any{"name": "halt"}, &struct{}{})
		select {
		case err := <-d.running:
			if err != nil {
				d.t.Fatalf("dlv continue: %v", err)
			}
			return
		case <-time.After(time.Second):
		}
	}
	d.t.Fatal("the program does not halt")
}

var (
	pidRE     = regexp.MustCompile(` pid (\d+)`)
	refusedRE = regexp.MustCompile(`^hgo ✗ not patched: a debugger has a breakpoint at the start of main\.greet$`)
	waitingRE = regexp.MustCompile(`^hgo › waiting for the debugger`)
	patchedRE = regexp.MustCompile(`^hgo ✓ patched`)
)

// TestDebugger saves files while Delve is attached. No save, breakpoint or
// detaching may crash or restart the program.
func TestDebugger(t *testing.T) {
	if _, err := exec.LookPath("dlv"); err != nil {
		t.Skip("needs dlv (github.com/go-delve/delve)")
	}
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": "module debugapp\n\ngo 1.25\n", "main.go": debugApp})
	addr := freeAddr(t)
	runs := filepath.Join(t.TempDir(), "runs")
	s := StartFlags(t, dir, ".", addr, []string{"-json", "-on-patch", "echo live >> " + runs}, addr)
	entry, err := strconv.ParseUint(s.Body("/"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(pidRE.FindStringSubmatch(s.Log())[1])
	if err != nil {
		t.Fatal(err)
	}
	d := attach(t, pid)
	expect := func(re *regexp.Regexp) {
		t.Helper()
		if line, ok := s.Wait(re, 30*time.Second); !ok {
			t.Fatalf("hgo did not print %v (last line: %q)", re, line)
		}
	}
	body := func(want string) {
		t.Helper()
		if got := s.Body("/greet"); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	src := debugApp
	save := func(old, new string) {
		t.Helper()
		src = strings.Replace(src, old, new, 1)
		writeFiles(t, dir, map[string]string{"main.go": src})
	}

	// A breakpoint where the jump goes: refused, until it is cleared.
	b := d.set(delveBreakpoint{Addr: entry})
	d.cont()
	save("v1", "v2")
	expect(refusedRE)
	d.halt()
	d.clear(b)
	d.cont()
	body("v1 11")
	save("+ 10", "+ 20")
	expect(patchedRE)
	body("v2 21")

	// One in a small function that is patched already.
	d.halt()
	b = d.set(delveBreakpoint{FunctionName: "main.small"})
	d.cont()
	got := make(chan string, 1)
	get := func() { _, _, b := s.Get("/greet"); got <- b }
	go get()
	select {
	case r := <-got: // it is behind the jump
		got <- r
		d.halt()
	case err := <-d.running:
		if err != nil {
			t.Fatalf("dlv continue: %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("no answer, and not at the breakpoint")
	}
	d.clear(b)
	d.cont()
	if r := <-got; r != "v2 21" {
		t.Fatalf("got %q with a breakpoint in the old code, want %q", r, "v2 21")
	}

	// A save while the program stands at a breakpoint waits for it.
	d.halt()
	b = d.set(delveBreakpoint{FunctionName: "main.handle"})
	d.cont()
	go get()
	d.stopped()
	save("v2", "v3")
	expect(waitingRE)
	d.clear(b)
	d.cont()
	expect(patchedRE)
	<-got
	body("v3 21")

	d.halt()
	d.call("Detach", map[string]any{"Kill": false}, &struct{}{})
	body("v3 21")
	if n := strings.Count(s.Log(), "● watching"); n != 1 {
		t.Errorf("the program was started %d times", n)
	}

	// Only the two patches are live saves.
	hooks := func() int { b, _ := os.ReadFile(runs); return strings.Count(string(b), "live") }
	for t0 := time.Now(); hooks() < 2 && time.Since(t0) < 20*time.Second; {
		time.Sleep(50 * time.Millisecond)
	}
	s.stop()
	if n := hooks(); n != 2 {
		t.Errorf("-on-patch ran %d times, want 2", n)
	}
	var events []string
	for line := range s.events {
		var e struct {
			Event     string
			Functions []string
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("%v: %s", err, line)
		}
		events = append(events, strings.TrimSpace(e.Event+" "+strings.Join(e.Functions, " ")))
	}
	want := []string{"building", "watching", "refused main.greet", "patched main.greet main.small",
		"waiting_for_debugger", "patched main.greet", "exited"}
	if !slices.Equal(events, want) {
		t.Errorf("events:\n got %q\nwant %q", events, want)
	}
}

// TestDebugSmall sets breakpoints in small functions without a frame after they
// were patched, on each instruction that the jump to the new code covers. The
// program must not notice. Delve writes the breakpoints without the program
// knowing, so nothing could refuse them.
func TestDebugSmall(t *testing.T) {
	if _, err := exec.LookPath("dlv"); err != nil {
		t.Skip("needs dlv (github.com/go-delve/delve)")
	}
	const app = `package main

import (
	"fmt"
	"net/http"
	"os"
	"reflect"
)

type pair struct{ a, b int }

//go:noinline
func sum(a, b int) int {
	a += b
	b ^= a
	return a*b + 1
}

//go:noinline
func (p *pair) swap() int {
	p.a, p.b = p.b, p.a
	return p.a - 1
}

//go:noinline
func is(n uint8) bool {
	return n&3 == 1
}

//go:noinline
func count(s []int) (n int) {
	for range s {
		n += 1
	}
	return n
}

//go:noinline
func none() (int, int) { return 0, 1 }

func handle(w http.ResponseWriter, r *http.Request) {
	x, y := none()
	fmt.Fprintln(w, sum(2, 3), (&pair{4, 5}).swap(), is(5), count(make([]int, 3)), x, y)
}

func addrs(w http.ResponseWriter, r *http.Request) {
	for _, f := range []any{sum, (*pair).swap, is, count, none} {
		fmt.Fprintln(w, reflect.ValueOf(f).Pointer())
	}
}

func main() {
	http.HandleFunc("/", handle)
	http.HandleFunc("/addrs", addrs)
	http.ListenAndServe(os.Args[1], nil)
}
`
	s := startOne(t, map[string]string{"main.go": app})
	var old []uint64 // before any patch
	for _, f := range strings.Fields(s.Body("/addrs")) {
		n, err := strconv.ParseUint(f, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		old = append(old, n)
	}
	pid, err := strconv.Atoi(pidRE.FindStringSubmatch(s.Log())[1])
	if err != nil {
		t.Fatal(err)
	}
	d := attach(t, pid)
	var at []uint64
	for _, f := range old {
		var reply struct {
			Disassemble []struct{ Loc struct{ PC uint64 } }
		}
		d.call("Disassemble", map[string]any{"StartPC": f, "EndPC": f + 9}, &reply)
		for _, in := range reply.Disassemble {
			if in.Loc.PC > f && in.Loc.PC < f+8 {
				at = append(at, in.Loc.PC)
			}
		}
	}
	if len(at) < 5 {
		t.Fatalf("only %d instructions", len(at))
	}
	src := app
	for i, edits := range [][]string{
		{"b + 1", "b + 2", "p.a - 1", "p.a - 2", "== 1", "== 2", "n += 1", "n += 2", "0, 1 }", "0, 2 }"},
		{"b + 2", "b + 3", "p.a - 2", "p.a - 3", "== 2", "== 3", "n += 2", "n += 3", "0, 2 }", "0, 3 }"},
	} {
		want := []string{"32 3 false 6 0 2", "33 2 false 9 0 3"}[i]
		src = strings.NewReplacer(edits...).Replace(src)
		d.cont()
		if i == 0 {
			step(t, s, "patch", map[string]string{"main.go": src}, Patched, want)
		} else {
			step(t, s, "patch them again, with the breakpoints", map[string]string{"main.go": src}, Patched, want)
		}
		if i == 1 {
			break
		}
		d.halt()
		var ids []int
		for _, pc := range at {
			ids = append(ids, d.set(delveBreakpoint{Addr: pc}))
		}
		d.cont()
		if got := s.Body("/"); got != want+"\n" {
			t.Fatalf("with breakpoints: %q, want %q", got, want)
		}
		d.halt()
		for _, id := range ids {
			d.clear(id)
		}
		d.cont()
		if got := s.Body("/"); got != want+"\n" {
			t.Fatalf("after clearing them: %q, want %q", got, want)
		}
		d.halt()
		for _, pc := range at {
			d.set(delveBreakpoint{Addr: pc})
		}
	}
	d.halt()
	d.call("Detach", map[string]any{"Kill": false}, &struct{}{}) // clears them
	if got := s.Body("/"); got != "33 2 false 9 0 3\n" {
		t.Fatalf("after detaching: %q", got)
	}
}
