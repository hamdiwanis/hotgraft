package trampoline

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unsafe"
)

// The variable that these tests set. Its two halves are always equal.
var (
	pair     = [4]int{1, 2, 3, 4}
	pairNext = [4]int{5, 6, 7, 8}
	pairOld  = pair
	sink     int
)

func value(shrinks bool) Value {
	return Value{Name: "pair", Addr: uintptr(unsafe.Pointer(&pair)), New: uintptr(unsafe.Pointer(&pairNext)), Size: unsafe.Sizeof(pair), Shrinks: shrinks,
		Holds: func() bool { return pair == pairOld }}
}

//go:noinline
func readPair(stop *bool) {
	for !*stop {
		sink += pair[0] + pair[2]
	}
}

//go:noinline
func readPointer(p *[4]int, stop *bool) {
	for !*stop {
		sink += p[0] + p[2]
	}
}

//go:noinline
func startPointer(ready chan<- bool, stop *bool) {
	ready <- true
	readPointer(&pair, stop)
}

//go:noinline
func compute(stop *bool) {
	for !*stop {
		sink++
	}
}

//go:noinline
func waitInUse(ready chan<- bool, until <-chan bool) {
	n := pair[0]
	ready <- true
	<-until
	sink += n + pair[1]
}

//go:noinline
func computeInUse(ready chan<- bool, stop *bool) {
	n := pair[0]
	ready <- true
	compute(stop)
	sink += n + pair[1]
}

// Whether a variable is written depends on where goroutines stopped.
func TestValues(t *testing.T) {
	const me = "github.com/hamdiwanis/hotgraft/internal/trampoline."
	for _, tc := range []struct {
		name          string
		run           func(ready chan<- bool, stop *bool, until <-chan bool)
		grows, shrink string // the function in the way, if any
	}{
		{"nothing", func(ready chan<- bool, _ *bool, until <-chan bool) { ready <- true; <-until }, "", ""},
		{"code without it", func(ready chan<- bool, stop *bool, _ <-chan bool) { ready <- true; compute(stop) }, "", ""},
		{"a loop that reads it", func(ready chan<- bool, stop *bool, _ <-chan bool) { ready <- true; readPair(stop) }, "readPair", "readPair"},
		{"a loop that has a pointer", func(ready chan<- bool, stop *bool, _ <-chan bool) { startPointer(ready, stop) }, "readPointer", "startPointer"},
		{"waiting", func(ready chan<- bool, _ *bool, until <-chan bool) { waitInUse(ready, until) }, "", "waitInUse"},
		{"calling code without it", func(ready chan<- bool, stop *bool, _ <-chan bool) { computeInUse(ready, stop) }, "", "computeInUse"},
	} {
		for _, shrinks := range []bool{false, true} {
			t.Run(fmt.Sprint(tc.name, ", shrinks ", shrinks), func(t *testing.T) {
				want := tc.grows
				if shrinks {
					want = tc.shrink
				}
				ready, until, done := make(chan bool), make(chan bool), make(chan bool)
				stop := new(bool)
				go func() {
					tc.run(ready, stop, until)
					close(done)
				}()
				<-ready
				time.Sleep(5 * time.Millisecond)
				_, err := RedirectAll(nil, value(shrinks))
				got := pair
				pair = pairOld
				*stop = true
				close(until)
				<-done

				if want == "" {
					if err != nil || got != pairNext {
						t.Errorf("%v, %v", got, err)
					}
					return
				}
				var ve *ValueError
				if !errors.As(err, &ve) || ve.Name != "pair" || !strings.HasPrefix(ve.Func, me) || !strings.Contains(ve.Func, want) {
					t.Errorf("got %v, want that %s was using it", err, want)
				}
				if got != pairOld {
					t.Errorf("was written all the same: %v", got)
				}
			})
		}
	}
}

// onHeap points to what only it and heapNext have.
var onHeap, heapNext *[4]int

// A value that is on the heap is written while the garbage collector is at work,
// and it loses neither that nor the one before, which a goroutine still has.
func TestValuesHeap(t *testing.T) {
	done, stop := make(chan bool), make(chan bool)
	go func() {
		defer close(done)
		var garbage [][]byte
		for {
			select {
			case <-stop:
				return
			default:
				runtime.GC()
				for i := range 500 {
					garbage = append(garbage, make([]byte, i%64))
				}
				garbage = garbage[:0]
			}
		}
	}()
	onHeap = &[4]int{}
	for i := range 200 {
		old := onHeap
		heapNext = &[4]int{i, i, i, i}
		if _, err := RedirectAll(nil, Value{Name: "onHeap", Addr: uintptr(unsafe.Pointer(&onHeap)), New: uintptr(unsafe.Pointer(&heapNext)), Size: unsafe.Sizeof(onHeap), Heap: true}); err != nil {
			t.Fatal(err)
		}
		heapNext = nil
		if last := max(i-1, 0); *onHeap != [4]int{i, i, i, i} || *old != [4]int{last, last, last, last} {
			t.Fatalf("%d: %v, and before %v", i, *onHeap, *old)
		}
	}
	close(stop)
	<-done
}

// readFiles and waitFiles are named like functions of package embed.
//
//go:linkname readFiles embed.readFiles
//go:noinline
func readFiles(stop *bool) {
	for !*stop {
		sink += pair[0] + pair[2]
	}
}

//go:linkname waitFiles embed.waitFiles
//go:noinline
func waitFiles(ready chan<- bool, until <-chan bool) {
	n := pair[0]
	ready <- true
	<-until
	sink += n
}

// The slice of an embed.FS is not written while code of package embed may have
// read half of it. That others have its address does not matter.
func TestValuesFiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(ready chan<- bool, stop *bool, until <-chan bool)
		want string // the function in the way, if any
	}{
		{"reading it", func(ready chan<- bool, stop *bool, _ <-chan bool) { ready <- true; readFiles(stop) }, "embed.readFiles"},
		{"waiting in package embed", func(ready chan<- bool, _ *bool, until <-chan bool) { waitFiles(ready, until) }, ""},
		{"code that has the address", func(ready chan<- bool, stop *bool, _ <-chan bool) { startPointer(ready, stop) }, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready, until, done := make(chan bool), make(chan bool), make(chan bool)
			stop := new(bool)
			go func() {
				tc.run(ready, stop, until)
				close(done)
			}()
			<-ready
			time.Sleep(5 * time.Millisecond)
			v := value(false)
			v.Files = true
			_, err := RedirectAll(nil, v)
			got := pair
			pair = pairOld
			*stop = true
			close(until)
			<-done
			if tc.want == "" {
				if err != nil || got != pairNext {
					t.Errorf("%v, %v", got, err)
				}
				return
			}
			var ve *ValueError
			if !errors.As(err, &ve) || ve.Name != "pair" || ve.Func != tc.want || got != pairOld {
				t.Errorf("got %v and %v, want that %s was using it", got, err, tc.want)
			}
		})
	}
}

//go:noinline
func redirected() string { return "old" }

//go:noinline
func redirectedTo() string { return "new" }

// Jumps and values are written together or not at all.
func TestValuesAndJumps(t *testing.T) {
	jump := Jump{funcAddr(redirected), funcAddr(redirectedTo)}
	defer func() { pair = pairOld }()

	pair[3] = 0 // the program's doing
	_, err := RedirectAll([]Jump{jump}, value(false))
	var ve *ValueError
	if !errors.As(err, &ve) || ve.Func != "" || redirected() != "old" || pair != [4]int{1, 2, 3, 0} {
		t.Fatalf("with a changed variable: %v, %v, %s", err, pair, redirected())
	}
	pair = pairOld

	// A breakpoint, there from the start or set when the jumps are written.
	readProgram(t)
	at := jump.From + uintptr(originalOf(jump.From).at)
	old := overwrite(t, at, trap())
	if _, err := RedirectAll([]Jump{jump}, value(false)); !errors.Is(err, ErrBreakpoint) || pair != pairOld {
		t.Errorf("with a breakpoint: %v, %v", err, pair)
	}
	overwrite(t, at, old)
	mu.Lock()
	setValues([]Value{value(false)})
	calls := 0
	err = whenQuiet([]*write{{all: true}}, func() verdict { calls++; return breakpoint })
	setValues(nil)
	mu.Unlock()
	if !errors.Is(err, ErrBreakpoint) || calls != 1 || pair != pairOld {
		t.Errorf("with a late breakpoint: %v, %v after %d calls", err, pair, calls)
	}

	ps, err := RedirectAll([]Jump{jump}, value(false))
	if err != nil || redirected() != "new" || pair != pairNext {
		t.Fatalf("%v, %v, %s", err, pair, redirected())
	}
	if err := ps[0].Undo(); err != nil || redirected() != "old" {
		t.Errorf("undo: %v, %s", err, redirected())
	}
}

// Neither the values nor the jumps are written while a goroutine is in a
// function that it has to leave before. Then they are, all at once.
func TestValuesLeft(t *testing.T) {
	jump, left := Jump{funcAddr(redirected), funcAddr(redirectedTo)}, []uintptr{funcAddr(holds), funcAddr(holdsDeep)}
	defer func() { pair = pairOld }()
	for name, fn := range map[string]func(chan bool){"called another": holds, "far up the stack": holdsDeep} {
		for _, js := range [][]Jump{{jump}, nil} { // the values are enough
			now := func() string {
				if js == nil {
					return "new"
				}
				return redirected()
			}
			ch := make(chan bool)
			go fn(ch)
			<-ch
			before := now()
			_, err := RedirectAllLeft(js, left, 20*time.Millisecond, value(false))
			var in *StillInError
			if !errors.As(err, &in) || in.Entry != funcAddr(fn) {
				t.Errorf("%s: got %v, want that it is running", name, err)
			}
			if now() != before || pair != pairOld {
				t.Errorf("%s: written all the same: %v, %s", name, pair, now())
			}
			time.AfterFunc(20*time.Millisecond, func() { ch <- true })
			ps, err := RedirectAllLeft(js, left, 10*time.Second, value(false))
			if err != nil || now() != "new" || pair != pairNext || len(ps) != len(js) {
				t.Fatalf("%s: once it returned: %v, %v, %s", name, err, pair, now())
			}
			for _, p := range ps {
				if err := p.Undo(); err != nil {
					t.Fatal(err)
				}
			}
			pair = pairOld
		}
	}
	if setting.left || setting.list != nil {
		t.Error("the values are still to be set")
	}
}

// The stack pointer of a stopped goroutine is where lookG expects it.
func TestSchedSP(t *testing.T) {
	ready, until := make(chan uintptr), make(chan bool)
	defer close(until)
	go func() {
		var local [8]int
		ready <- uintptr(unsafe.Pointer(&local))
		<-until
		sink += local[0]
	}()
	local := <-ready
	time.Sleep(5 * time.Millisecond)
	found := false
	w := stopTheWorld(0)
	forEachGRace(func(gp unsafe.Pointer) {
		if b := (*[2]uintptr)(gp); b[0] <= local && local < b[1] && readgstatus(gp)&^gScan != gDead {
			sp := *(*uintptr)(unsafe.Add(gp, schedSP))
			found = b[0] < sp && sp < local && local-sp < 1024
		}
	})
	startTheWorld(w)
	if !found {
		t.Error("runtime.g has another layout")
	}
}

type mapKey struct {
	a any
	b [40]string
}

// The runtime's functions that compare and hash keys have the names that
// comparing expects: hashing a key that can't be hashed panics in the middle
// of it.
func TestComparing(t *testing.T) {
	var names []string
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
		pcs := make([]uintptr, 32)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(0, pcs)])
		n := 0
		for more := true; more; {
			var f runtime.Frame
			f, more = frames.Next()
			names = append(names, f.Function)
			if comparing(f.Function) {
				n++
			}
			if strings.HasSuffix(f.Function, ".TestComparing") {
				break
			}
		}
		if n < 2 {
			t.Errorf("only %d of these are known to compare keys: %v", n, names)
		}
	}()
	m := map[mapKey]int{{a: 1}: 1}
	sink += m[mapKey{a: []int{}}]
}

// The code of a function tells whether it refers to a variable.
func TestUsedBy(t *testing.T) {
	mu.Lock()
	defer mu.Unlock()
	setValues([]Value{value(false)})
	defer setValues(nil)
	for _, tc := range []struct {
		f    any
		want int
	}{{readPair, 0}, {startPointer, 0}, {waitInUse, 0}, {readPointer, -1}, {compute, -1}} {
		f := findfunc(funcAddr(tc.f))
		for range 2 { // the second time from memory
			if got := usedBy(f); got.any != tc.want || got.shrinker != -1 {
				t.Errorf("%s: got %d, %d, want %d, -1", funcname(f), got.any, got.shrinker, tc.want)
			}
		}
	}

	if runtime.GOARCH == "arm64" {
		// The offset within the page is the one that the instruction has.
		pair := new([2]uint32)
		page := uintptr(unsafe.Pointer(pair)) &^ 0xFFF
		for _, tc := range []struct {
			next uint32
			at   uintptr
		}{
			{0x91008022, 32},     // ADD $32, R1, R2
			{0x39408022, 32},     // MOVBU 32(R1), R2
			{0x79804022, 32},     // MOVH 32(R1), R2
			{0xB9402022, 32},     // MOVWU 32(R1), R2
			{0xF9401022, 32},     // MOVD 32(R1), R2
			{0xF9001022, 32},     // MOVD R2, 32(R1)
			{0xFD401022, 32},     // FMOVD 32(R1), F2
			{0x3DC00822, 32},     // FMOVQ 32(R1), F2
			{0x3D800822, 32},     // FMOVQ F2, 32(R1)
			{0xF97FFC22, 0x7FF8}, // MOVD 32760(R1), R2: not in the page
		} {
			pair[0], pair[1] = 0x90000001, tc.next // ADRP 0(PC), R1
			for at := uintptr(0); at < 0x1000; at++ {
				setValues([]Value{{Name: "v", Addr: page + at, Size: 1}})
				u := use{0, -1, -1}
				if scanCode(uintptr(unsafe.Pointer(pair)), uintptr(unsafe.Pointer(pair))+8, &u); (u.any == 0) != (at == tc.at) {
					t.Fatalf("%#x refers to %d: %v", tc.next, at, u.any == 0)
				}
			}
		}
		setValues([]Value{value(false)})
		// A breakpoint may hide the instruction that refers to it.
		code := []uint32{0x90000000, 0xD4200000, 0xD503201F}
		start, u := uintptr(unsafe.Pointer(&code[0])), use{0, -1, -1}
		scanCode(start+8, start+12, &u)
		if u.any != -1 {
			t.Errorf("a NOP refers to %d", u.any)
		}
		if scanCode(start+4, start+12, &u); u.any != 0 {
			t.Error("a breakpoint hides a reference")
		}
		return
	}

	// LEAQ 0x5ba6(PC), DX refers to what is there, and not to what the ModRM
	// byte and three bytes of the displacement would.
	code := []byte{0x48, 0x8D, 0x15, 0xA6, 0x5B, 0, 0}
	start := uintptr(unsafe.Pointer(&code[0]))
	for _, tc := range []struct {
		addr uintptr
		want int
	}{{start + 7 + 0x5BA6, 0}, {start + 6 + 0x5BA615, -1}} {
		setValues([]Value{{Name: "v", Addr: tc.addr, Size: 1}})
		u := use{0, -1, -1}
		if scanCode(start, start+uintptr(len(code)), &u); u.any != tc.want {
			t.Errorf("a reference to %#x: got %d, want %d", tc.addr-start, u.any, tc.want)
		}
	}
}
