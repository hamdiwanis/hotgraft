package agent

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"slices"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// testState is what hgo test, which started the program, wants of its tests.
type testState struct {
	mark  string
	run   chan *testRequest
	end   chan struct{} // a request to let TestMain go on
	ended bool
	// before is what the variables of the program had in them before the first
	// run, after TestMain set up what the tests need.
	before map[string][]byte
}

// tests.mark is "" in every other program.
var tests = testState{run: make(chan *testRequest), end: make(chan struct{}, 1)}

// testRequest is a request to run the tests.
type testRequest struct {
	vars map[string]int64
	resp proto.Response
	done chan struct{}
}

// forTests looks for hgo test's variable, before any test can see it.
func forTests() {
	tests.mark = os.Getenv(proto.TestEnv)
	_ = os.Unsetenv(proto.TestEnv)
}

// RunTests is testing.M.Run in a program that hgo test made: it calls run,
// which runs the tests once and returns the exit code, each time hgo asks for
// it, and returns the last code when hgo wants the program to end. So all that
// TestMain made before m.Run is there for every run, and what follows m.Run
// happens once, at the end.
func RunTests(run func() int) int {
	if tests.mark == "" {
		return run()
	}
	if tests.ended {
		fmt.Fprintln(os.Stderr, "hotgraft: TestMain runs the tests again: left out, hgo test takes them to be run once")
		return 0
	}
	stdout := os.Stdout // a test may replace it
	code := 0
	for {
		select {
		case <-tests.end:
			tests.ended = true
			return code
		case req := <-tests.run:
			if tests.before == nil {
				tests.before = variables(req.vars)
			}
			code = run()
			for name, data := range variables(req.vars) {
				if !bytes.Equal(data, tests.before[name]) {
					req.resp.Changed = append(req.resp.Changed, name)
				}
			}
			slices.Sort(req.resp.Changed)
			// hgo reads the output from a pipe, and finds the end by this.
			fmt.Fprint(stdout, tests.mark)
			req.resp.Code = code
			close(req.done)
		}
	}
}

// set notes that a patch gave the variable name a new initial value: the next
// run starts with it, as a new process would. mu is held, and no run is under way.
func (t *testState) set(name string) {
	if data, ok := t.before[name]; ok {
		addr := hostSyms[name]
		t.before[name] = bytes.Clone(unsafe.Slice(*(**byte)(unsafe.Pointer(&addr)), len(data)))
	}
}

// variables returns what is in those of the variables, given with their sizes,
// that the program has. What they point to is not looked at. A goroutine that
// a test left behind can change one meanwhile, which does no harm here.
func variables(sizes map[string]int64) map[string][]byte {
	mu.Lock()
	defer mu.Unlock()
	out := map[string][]byte{}
	if readHostSyms() != nil {
		return out // as if none changed
	}
	for name, size := range sizes {
		if addr := hostSyms[name]; addr != 0 {
			out[name] = bytes.Clone(unsafe.Slice(*(**byte)(unsafe.Pointer(&addr)), size))
		}
	}
	return out
}

// test answers a request of hgo test. A run is answered when it is over.
func test(req proto.Request) proto.Response {
	resp := proto.Response{OK: true, Instance: instance}
	switch {
	case tests.mark == "":
		return proto.Response{Error: "not a program of hgo test"}
	case req.Test == proto.TestRun:
		callbacksDone(time.Time{}) // they may be making anew what the tests use
		run := &testRequest{vars: req.Vars, resp: resp, done: make(chan struct{})}
		tests.run <- run // waits for TestMain to get to m.Run
		<-run.done
		return run.resp
	default:
		select {
		case tests.end <- struct{}{}:
		default:
		}
	}
	return resp
}

// start runs proto.Serve, and what it starts, in the background. In a program of hgo
// test, the runtime takes these goroutines for its own, by the names of their
// functions: tests that look for goroutines left behind, or count them, must
// not find any that go test does not have.
func start(ln net.Listener) {
	if tests.mark == "" {
		go proto.Serve(ln, answer)
		return
	}
	hidden.ln, hidden.conns = ln, make(chan net.Conn)
	go hiddenServe()
}

// hidden is what the hidden goroutines work on: the compiler wraps a go
// statement with arguments in a function of this package.
var hidden struct {
	ln    net.Listener
	conns chan net.Conn
}

//go:linkname hiddenServe runtime.hotgraftServe
func hiddenServe() {
	proto.Accept(hidden.ln, func(c net.Conn) {
		go hiddenAnswer()
		hidden.conns <- c
	})
}

//go:linkname hiddenAnswer runtime.hotgraftAnswer
func hiddenAnswer() { proto.Answer(<-hidden.conns, answer) }
