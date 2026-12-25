package trampoline

import (
	"errors"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

//go:noinline
func stay(ch chan bool) { ch <- true; <-ch }

//go:noinline
func holds(ch chan bool) { stay(ch); work() }

//go:noinline
func deep(n int, ch chan bool) {
	if n > 0 {
		deep(n-1, ch)
		return
	}
	stay(ch)
}

//go:noinline
func holdsDeep(ch chan bool) { deep(500, ch); work() }

//go:noinline
func given(a *state, b int, ch chan bool) { ch <- a != nil && b == 1 }

//go:noinline
func starts(a *state, ch chan bool) { go given(a, 1, ch) }

//go:noinline
func defers(ch chan bool) {
	defer given(nil, 1, ch)
	panic("x")
}

// goStatement returns the entry of the function the compiler made for the go
// statement in starts. The linker puts it near.
func goStatement(t *testing.T) uintptr {
	for f := funcAddr(starts); ; {
		f = end(f)
		for i := uintptr(0); runtime.FuncForPC(f+i) == nil; i++ {
			if i == 1000 {
				t.Fatal("starts.gowrap1 not found")
			}
		}
		if strings.HasSuffix(runtime.FuncForPC(f).Name(), ".starts.gowrap1") {
			return f
		}
	}
}

func TestWaitLeft(t *testing.T) {
	const short = 20 * time.Millisecond
	in := []uintptr{funcAddr(target), funcAddr(holds), funcAddr(holdsDeep), funcAddr(leaf)}
	if f := WaitLeft(in, short); f != 0 {
		t.Fatalf("in %s, want none", runtime.FuncForPC(f).Name())
	}
	if f := WaitLeft(nil, short); f != 0 {
		t.Fatal("nothing to leave, but not left")
	}
	for name, fn := range map[string]func(chan bool){"a function that called another": holds, "one far up the stack": holdsDeep} {
		ch := make(chan bool)
		go fn(ch)
		<-ch
		t0 := time.Now()
		if f := WaitLeft(in, short); f != funcAddr(fn) {
			t.Errorf("%s: in %#x, want %#x", name, f, funcAddr(fn))
		}
		if d := time.Since(t0); d < short {
			t.Errorf("%s: gave up after %v", name, d)
		}
		time.AfterFunc(short, func() { ch <- true })
		if f := WaitLeft(in, time.Minute); f != 0 {
			t.Errorf("%s: in %#x after it returned", name, f)
		}
	}
}

// TestWaitLeftOften: a goroutine is in the function nearly all the time, and
// sleeps for as long as the timer needs in between. A look that comes after a
// sleep of its own always finds it there again.
func TestWaitLeftOften(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	stop, stopped := make(chan bool), make(chan bool)
	go func() {
		defer close(stopped)
		for {
			select {
			case <-stop:
				return
			default:
				sleeps()
				time.Sleep(time.Millisecond)
			}
		}
	}()
	for i := range 10 {
		time.Sleep(3 * time.Millisecond)
		if WaitLeft([]uintptr{funcAddr(sleeps)}, 500*time.Millisecond) != 0 {
			t.Errorf("%d: in it all the time", i)
		}
	}
	close(stop)
	<-stopped
}

//go:noinline
func sleeps() { time.Sleep(5 * time.Millisecond) }

// TestWaitLeftNotStarted looks at goroutines that have not run yet: the only
// thing on their stack is the function made for the go statement.
func TestWaitLeftNotStarted(t *testing.T) {
	wrapper := goStatement(t)
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	ch, seen := make(chan bool, 1000), 0
	for range 200 {
		starts(new(state), ch)
		if WaitLeft([]uintptr{wrapper}, 0) == wrapper {
			seen++
		}
		<-ch
	}
	t.Logf("seen before it ran: %d of 200", seen)
	if seen == 0 {
		t.Error("a goroutine that has not run yet was never seen")
	}
}

// TestWaitLeftBusy does it while goroutines start others, panic and block in
// all kinds of ways: every stack has to be walked to its end.
func TestWaitLeftBusy(t *testing.T) {
	stop := make(chan bool)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ch := make(chan bool, 1)
			for {
				select {
				case <-stop:
					return
				default:
				}
				func() {
					defer func() { _ = recover() }()
					defers(ch)
				}()
				<-ch
				starts(new(state), ch)
				<-ch
				time.Sleep(time.Microsecond)
				deep(100, func() chan bool { c := make(chan bool); go func() { <-c; c <- true }(); return c }())
			}
		}()
	}
	n := 0
	for t0 := time.Now(); time.Since(t0) < 2*time.Second; n++ {
		if f := WaitLeft([]uintptr{funcAddr(target)}, 0); f != 0 {
			t.Fatalf("round %d: a stack that was not walked to its end", n)
		}
	}
	close(stop)
	wg.Wait()
	t.Logf("%d rounds", n)
}

// TestWaitLeftMoments waits for a function that is called again and again, and
// is left for a sixth of the time.
func TestWaitLeftMoments(t *testing.T) {
	stop, done := make(chan bool), make(chan bool)
	go func() {
		defer close(done)
		ch := make(chan bool, 1)
		for {
			select {
			case <-stop:
				return
			default:
			}
			go func() { time.Sleep(5 * time.Millisecond); ch <- true }()
			returns(ch)
			time.Sleep(time.Millisecond)
		}
	}()
	missed := 0
	for i := range 100 {
		time.Sleep(time.Duration(i%7) * time.Millisecond) // not the same moment again
		if WaitLeft([]uintptr{funcAddr(returns)}, 500*time.Millisecond) != 0 {
			missed++
		}
	}
	close(stop)
	<-done
	if missed > 0 {
		t.Errorf("%d of 100 times, there was no moment without the function", missed)
	}
}

//go:noinline
func returns(ch chan bool) { <-ch }

func TestIn(t *testing.T) {
	in := []uintptr{funcAddr(target), funcAddr(holds), funcAddr(holdsDeep), funcAddr(leaf)}
	check := func(when string, want ...uintptr) {
		t.Helper()
		got := In(in)
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: in %#x, want %#x", when, got, want)
		}
	}
	check("nothing runs")
	a, b, c := make(chan bool), make(chan bool), make(chan bool)
	go holds(a)
	<-a
	check("one", funcAddr(holds))
	go holdsDeep(b)
	<-b
	go holds(c)
	<-c
	check("two", funcAddr(holds), funcAddr(holdsDeep))
	defer func(n int) { maxFrames = n }(maxFrames)
	maxFrames = 100
	check("too much to look at")
	a <- true
	b <- true
	c <- true
}

// TestInNotStarted: a goroutine that has not run yet is not in its function, but
// about to call it, which WaitLeft makes no difference of.
func TestInNotStarted(t *testing.T) {
	wrapper := []uintptr{goStatement(t)}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	ch := make(chan bool, 1000)
	for range 200 {
		starts(new(state), ch)
		if in := In(wrapper); len(in) > 0 {
			t.Fatal("a goroutine is in a function that it has not begun")
		}
		<-ch
	}
}

func TestEnd(t *testing.T) {
	for _, f := range []uintptr{funcAddr(target), funcAddr(holds), funcAddr(TestWaitLeftBusy)} {
		e := end(f)
		if !inFunc(f, e-1) || inFunc(f, e) {
			t.Errorf("%s: end %#x is not that of %#x", runtime.FuncForPC(f).Name(), e, f)
		}
	}
}

//go:noinline
func version() int { return 1 }

//go:noinline
func version2() int { return 2 }

//go:noinline
func version3() int { return 3 }

// asks returns whether both of its calls got to the same version.
//
//go:noinline
func asks() bool {
	a := version()
	time.Sleep(200 * time.Microsecond)
	return a == version()
}

// TestRedirectAllLeft redirects a function that others call twice: none of them
// may get to the old one first and then to the new one.
func TestRedirectAllLeft(t *testing.T) {
	const short = 20 * time.Millisecond
	js := []Jump{{funcAddr(version), funcAddr(version2)}}

	// Someone stays in a function.
	ch := make(chan bool)
	go holds(ch)
	<-ch
	in := (*StillInError)(nil)
	if ps, err := RedirectAllLeft(js, []uintptr{funcAddr(asks), funcAddr(holds)}, short); !errors.As(err, &in) || in.Entry != funcAddr(holds) || ps != nil {
		t.Errorf("with a goroutine in holds: %v, %v", ps, err)
	}
	if n := version(); n != 1 {
		t.Errorf("after the failure: version %d, want 1", n)
	}
	time.AfterFunc(short, func() { ch <- true })
	ps, err := RedirectAllLeft(js, []uintptr{funcAddr(asks), funcAddr(holds)}, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if n := version(); n != 2 {
		t.Errorf("version %d, want 2", n)
	}
	if err := ps[0].Undo(); err != nil {
		t.Fatal(err)
	}

	mixed := func(entries ...uintptr) int32 {
		var stop atomic.Bool
		var mixed atomic.Int32
		var wg sync.WaitGroup
		for range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for !stop.Load() {
					if !asks() {
						mixed.Add(1)
					}
					time.Sleep(200 * time.Microsecond)
				}
			}()
		}
		for i := range 100 {
			to := []uintptr{funcAddr(version2), funcAddr(version3)}[i%2]
			if _, err := RedirectAllLeft([]Jump{{funcAddr(version), to}}, entries, time.Minute); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
		stop.Store(true)
		wg.Wait()
		return mixed.Load()
	}
	if n := mixed(funcAddr(asks)); n > 0 {
		t.Errorf("%d calls of asks got to both versions", n)
	}
	if n := mixed(); n == 0 {
		t.Error("no call of asks got to both versions without waiting: this test shows nothing")
	}
}
