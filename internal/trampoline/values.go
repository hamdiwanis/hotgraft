package trampoline

import (
	"runtime"
	"strings"
	"time"
	"unsafe"
)

// RedirectAll can also give variables a new value, in the same stop of the
// world as it writes the jumps: new code never sees an old value, nor old code
// a new one. A variable is written as plain memory, so four things must hold.
//
// No goroutine may have read half of the variable. A string is a pointer and a
// length, and code loads them one after the other. A goroutine stopped at a
// call has not: the compiler gives each load the state of memory that it
// belongs to, a call makes a new one, and so all the loads that belong together
// come before or after the call. One that was preempted asynchronously, or is
// in a system call, can have stopped between any two instructions. For it to
// go on with the other half it needs the address of the variable, which it
// has
//
//   - from the function it stopped in, whose code then spells the address out:
//     in an instruction relative to the PC on amd64, in ADRP and the
//     instruction after it on arm64 (values_amd64.go, values_arm64.go); or
//   - in a register or in its stack frame. The registers are on its stack, where
//     runtime.asyncPreempt saves them.
//
// So a goroutine that stopped that way is in the way if the code of the
// function refers to the variable, or if an address in the variable is anywhere
// on its stack. That a function above it refers to the variable does not
// matter: that one stopped at a call. The functions that refer to a variable
// need not be known, whatever package they are in and however old they are.
//
// The runtime and package reflect are never preempted asynchronously. But the
// runtime may stop at a call while it hashes, compares or stores a map key,
// or compares two values, that it was given the address of, and expects
// the same bytes afterwards. A goroutine that is doing so is treated like the
// others.
//
// No function may be under way that would panic. If a slice gets shorter, a
// loop over it by index runs past its end. For a value that shrinks, no
// goroutine may be in a function that refers to the variable, however far up.
// That does not find code that has a pointer to the variable from somewhere
// else: hgo restarts if the source makes one.
//
// No old code may start that the new value was not made for. Whoever calls a
// function that has a jump gets the new one. But one whose signature changed has
// none, and a call that is under way can still get to it. So the agent has
// RedirectAllLeft wait for a stop in which nothing is in a function that calls
// such a one either. From then on nothing gets there. Functions that the source
// no longer has, and closures that keep their old code, have no jump either: hgo
// restarts if one refers to a variable whose value shrinks.
//
// The garbage collector must find everything that is in use. It is stopped too,
// and no store here goes through its write barrier, in a mark phase either.
// This is right as long as neither what the variable pointed to nor what it
// points to now is only reachable through the variable. Holds has to see to
// that: both are memory of the program's image or of modules, and modules are
// never unloaded. For a value on the heap (Value.Heap), the stop has to be one at
// which the collector is not marking. Then there is nothing to tell it: when it
// marks the next time, it finds the new value in the variable, and the old one
// wherever a goroutine still has it.

// Value is a variable to write.
type Value struct {
	Name string
	Addr uintptr // of the variable
	New  uintptr // of the value to copy there
	Size uintptr
	// Shrinks is as in proto.Value.
	Shrinks bool
	// Holds reports whether the variable holds what the caller expects. It is
	// called while the world is stopped: it may not allocate or block. It can
	// be nil, for memory that the Holds of another Value looks at.
	Holds func() bool
	// Heap means that what is there, or comes there, can point to the heap.
	Heap bool
	// Type is set for a type descriptor instead of a variable. Code that refers
	// to one doesn't read it, so a goroutine may stop there.
	Type bool
	// Files is set for the slice that an embed.FS points to. Only functions of
	// package embed read it, and they call nothing between its words. Any other
	// code may have its address, that is the FS, so a goroutine is only in the way
	// if it was preempted in one of those.
	Files bool
}

// funcInfo mirrors runtime.funcInfo.
type funcInfo struct {
	fn    *runtime.Func
	datap unsafe.Pointer
}

// writeBarrier begins like the variable of the runtime, which tells whether the
// garbage collector is marking.
//
//go:linkname writeBarrier runtime.writeBarrier
var writeBarrier struct {
	enabled bool
	_       [3]byte
	_       uint64
}

//go:linkname findfunc runtime.findfunc
func findfunc(pc uintptr) funcInfo

//go:linkname funcname runtime.funcname
func funcname(f funcInfo) string

// Setting returns where setting is. The address behind a variable, which is in
// there, looks like a pointer to what comes next in memory.
func Setting() [2]uintptr {
	p := uintptr(unsafe.Pointer(&setting))
	return [2]uintptr{p, p + unsafe.Sizeof(setting)}
}

// setting is what whenQuiet writes besides code, and what it needs to find out
// if it can. Like scan, it is created up front.
var setting struct {
	list    []Value
	left    bool    // like write.left, for the values
	lo, hi  uintptr // all variables are in [lo, hi), but not types and files
	files   string  // one with Files set
	shrinks bool    // one of them does
	heap    bool    // one of them has Value.Heap
	changed string  // one that did not hold what was expected
	busy    bool
	marking bool     // and that is because the garbage collector is marking
	by      funcInfo // the function that a goroutine in the way is in
	of      string   // the variable it refers to
	pcs     [64]uintptr
	memo    [4096]use
}

// use tells which variables the code of a function refers to: an index in
// setting.list, or -1.
type use struct {
	entry         uintptr
	any, shrinker int
}

func setValues(vs []Value) {
	setting.list, setting.lo, setting.hi, setting.shrinks, setting.changed = vs, 0, 0, false, ""
	setting.left, setting.by, setting.of, setting.files, setting.heap = false, funcInfo{}, "", "", false
	clear(setting.memo[:])
	for _, v := range vs {
		if v.Files {
			setting.files = v.Name
		}
		if v.Type || v.Files {
			continue
		}
		if setting.hi == 0 || v.Addr < setting.lo {
			setting.lo = v.Addr
		}
		setting.hi = max(setting.hi, v.Addr+v.Size)
		setting.shrinks = setting.shrinks || v.Shrinks
		setting.heap = setting.heap || v.Heap
	}
}

// settable reports whether the values can be written in this stop of the world.
func settable() bool {
	if setting.marking = setting.heap && writeBarrier.enabled; setting.marking {
		setting.busy, setting.of = true, setting.list[0].Name
		return false
	}
	forEachGRace(lookG)
	return !setting.busy
}

// waitForMark waits a while for the garbage collector to have marked everything,
// if it is at it. Stopping the world again and again would only hold it up.
func waitForMark() {
	for i := 0; i < 100 && writeBarrier.enabled; i++ {
		time.Sleep(time.Millisecond)
	}
}

// expected reports whether every variable holds what it should. Only when it is
// settable are none of them half written by the program.
func expected() bool {
	for i := range setting.list {
		if v := &setting.list[i]; v.Holds != nil && !v.Holds() {
			setting.changed = v.Name
			return false
		}
	}
	return true
}

// store writes the values.
func store() {
	for i := range setting.list {
		v := &setting.list[i]
		n := v.Size
		if (v.Addr|v.New)%8 == 0 {
			// Not as pointers: see above for why there are no write barriers.
			for o := uintptr(0); o+8 <= n; o += 8 {
				*(*uint64)(unsafe.Pointer(v.Addr + o)) = *(*uint64)(unsafe.Pointer(v.New + o))
			}
			n %= 8
		}
		for o := v.Size - n; o < v.Size; o++ {
			*(*byte)(unsafe.Pointer(v.Addr + o)) = *(*byte)(unsafe.Pointer(v.New + o))
		}
	}
}

// ValueError is why the values were not written, and nothing else either.
type ValueError struct {
	Name string // of a variable
	// Func is the function that was using it whenever whenQuiet looked. If it
	// is empty, the variable does not hold what was expected.
	Func string
}

func (e *ValueError) Error() string {
	if e.Func == "" {
		return e.Name + " does not hold what was expected"
	}
	return e.Name + " was in use all the time, by " + e.Func
}

// valueError returns the ValueError that whenQuiet ends with, if it does. err
// is what retry returned.
func valueError(err error) error {
	switch {
	case setting.changed != "":
		return &ValueError{Name: setting.changed}
	case err == errBusy && setting.busy && setting.marking:
		return &ValueError{setting.of, "the garbage collector"}
	case err == errBusy && setting.busy:
		return &ValueError{setting.of, funcname(setting.by)}
	}
	return nil
}

const (
	gSyscall = 3
	// schedSP is the offset of runtime.g.sched.sp: after the stack bounds (2
	// words), two stack guards, _panic, _defer and m. TestSchedSP checks it.
	schedSP = 56
)

// lookG sets setting.busy if gp is in the way.
var lookG = func(gp unsafe.Pointer) {
	if setting.busy {
		return
	}
	st := readgstatus(gp) &^ gScan
	switch st {
	case gIdle, gDead, gDeadExtra:
		return
	}
	var here byte
	bounds := (*[2]uintptr)(gp)
	if sp := uintptr(unsafe.Pointer(&here)); bounds[0] <= sp && sp < bounds[1] {
		return // this one
	}

	// Its frames, innermost first: those of the runtime and then the function
	// that called it, or that was interrupted.
	own, async, look := true, false, st == gSyscall
	var top funcInfo // that function
	for skip := 0; ; {
		n := gcallers(gp, skip, setting.pcs[:])
		for _, pc := range setting.pcs[:n] {
			f := findfunc(pc - 1)
			if f.fn == nil {
				continue
			}
			if own {
				switch name := funcname(f); {
				case strings.HasPrefix(name, "runtime.asyncPreempt"):
					async = true
					continue
				case comparing(name):
					look = true
					continue
				case strings.HasPrefix(name, "runtime.") && !async, strings.HasPrefix(name, "internal/runtime/") && !async:
					continue
				}
				own, top = false, f
				if async {
					look = true
					if setting.files != "" && strings.HasPrefix(funcname(f), "embed.") {
						setting.busy, setting.by, setting.of = true, f, setting.files
						return
					}
					if i := usedBy(f).any; i >= 0 {
						setting.busy, setting.by, setting.of = true, f, setting.list[i].Name
						return
					}
				}
			}
			if !setting.shrinks {
				break
			}
			if i := usedBy(f).shrinker; i >= 0 {
				setting.busy, setting.by, setting.of = true, f, setting.list[i].Name
				return
			}
		}
		if n < len(setting.pcs) || !own && !setting.shrinks {
			break
		}
		skip += n
	}
	if !look {
		return
	}
	sp := *(*uintptr)(unsafe.Add(gp, schedSP)) &^ 7
	if sp < bounds[0] || sp > bounds[1] {
		setting.busy, setting.of = true, setting.list[0].Name // can't tell
		return
	}
	for ; sp+8 <= bounds[1]; sp += 8 {
		p := *(*uintptr)(unsafe.Pointer(sp))
		if p < setting.lo || p > setting.hi {
			continue
		}
		for i := range setting.list {
			// The end counts too: copying loops may leave it there.
			if v := &setting.list[i]; v.Size > 0 && !v.Files && v.Addr <= p && p <= v.Addr+v.Size {
				setting.busy, setting.by, setting.of = true, top, v.Name
				return
			}
		}
	}
}

// comparing reports whether a function of the runtime, or one the compiler made
// for a type, may be in the middle of hashing or comparing values in memory.
func comparing(name string) bool {
	return strings.HasPrefix(name, "type:.") || strings.HasPrefix(name, "internal/runtime/maps.") || strings.HasPrefix(name, "runtime.map")
}

// usedBy finds out which variables f's code refers to, once for each function
// as long as there is room to remember it.
func usedBy(f funcInfo) use {
	entry := f.fn.Entry()
	const n = uintptr(len(setting.memo))
	slot := (*use)(nil)
	for i := range uintptr(16) {
		if s := &setting.memo[(entry>>4+i)%n]; s.entry == entry {
			return *s
		} else if s.entry == 0 {
			slot = s
			break
		}
	}
	// The end is where another function starts. Those are aligned to 16 bytes
	// at least.
	end := entry + 16
	for g := findfunc(end); g.fn == f.fn; g = findfunc(end) {
		end += 16
	}
	u := use{entry, -1, -1}
	scanCode(entry, end, &u)
	if slot != nil {
		*slot = u
	}
	return u
}

// refers notes that the code refers to an address.
func (u *use) refers(addr uintptr) {
	if addr < setting.lo || addr >= setting.hi {
		return
	}
	for i := range setting.list {
		if v := &setting.list[i]; !v.Files && v.Addr <= addr && addr < v.Addr+v.Size {
			u.any = i
			if v.Shrinks {
				u.shrinker = i
			}
		}
	}
}
