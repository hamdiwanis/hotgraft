package trampoline

import (
	"encoding/binary"
	"runtime"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/goloader/x86asm"
)

// The padding before a stub's jump is not a reload. Taken for one, it kept the
// stub from being rerouted, and a function that is always busy from being
// patched. A program the size of this one has dozens of such stubs.
func TestStubPadding(t *testing.T) {
	stubs, padded := 0, 0
	for pc := funcAddr(runtime.GC); runtime.FuncForPC(pc) != nil; {
		entry := runtime.FuncForPC(pc).Entry()
		if s, ok := findStub(entry, code(entry, int(funcEnd(entry)-entry))); ok {
			stubs++
			reloads, nops := 0, 0
			for at := s.lo; at < s.hi; {
				inst, err := x86asm.Decode(code(at, 16), 64)
				if err != nil {
					t.Fatalf("%s: %v", runtime.FuncForPC(pc).Name(), err)
				}
				switch inst.Op {
				case x86asm.NOP:
					nops++
				case x86asm.JMP:
				default:
					reloads++
				}
				at += uintptr(inst.Len)
			}
			if nops > 0 {
				padded++
			}
			if len(s.reloads) != reloads {
				t.Errorf("%s: %d reloads, want %d (and %d NOPs): %x", runtime.FuncForPC(pc).Name(), len(s.reloads), reloads, nops, s.reloads)
			}
		}
		for pc = entry; runtime.FuncForPC(pc) != nil && runtime.FuncForPC(pc).Entry() == entry; {
			pc += 32 // functions start at multiples of 32
		}
	}
	t.Logf("%d of %d stubs have padding", padded, stubs)
	if padded == 0 {
		t.Error("no stub with padding to test with")
	}
}

// Every function of this program whose stub reloads nothing can be made to go
// on in a thunk, however little room there is behind it. The thunk has all of
// the stack check, or it would come back to the stub without end.
func TestMakeThunk(t *testing.T) {
	saved, err := thunkSpace()
	if err != nil {
		t.Fatal(err)
	}
	const jumpLen = 5
	n, tight, nops, tls := 0, 0, 0, 0
	branches := map[int]int{}
	for pc := funcAddr(runtime.GC); runtime.FuncForPC(pc) != nil; {
		f := runtime.FuncForPC(pc)
		entry := f.Entry()
		o := &original{code: code(entry, int(funcEnd(entry)-entry))}
		if o.stub, o.hasStub = findStub(entry, o.code); o.hasStub && len(o.stub.reloads) == 0 {
			if loadsTLS(o.code) {
				if _, _, _, moved := makeThunk(entry, o, jumpLen, saved); moved != 0 {
					t.Errorf("%s: a thunk with an instruction that is relative to its address", f.Name())
				}
				tls++
				goto next
			}
			n++
			thunk, from, jump, moved := makeThunk(entry, o, jumpLen, saved)
			if moved < jumpLen {
				t.Errorf("%s: no thunk", f.Name())
			} else {
				branches[checkThunk(t, f.Name(), entry, o, saved, thunk, from, jump, moved)]++
			}
			if entry+uintptr(len(o.code)) < o.stub.lo+jumpLen {
				tight++
			}
			if o.stub.back != o.stub.lo {
				nops++
			}
		}
	next:
		for pc = entry; runtime.FuncForPC(pc) != nil && runtime.FuncForPC(pc).Entry() == entry; {
			pc += 32 // functions start at multiples of 32
		}
	}
	if tls > 0 && runtime.GOOS != "windows" {
		t.Errorf("%d functions load the goroutine relative to their address, want that on Windows only", tls)
	}
	t.Logf("%d stubs, %d with less than %d bytes behind the call, %d with a NOP there; branches of the check: %v", n, tight, jumpLen, nops, branches)
	if tight == 0 || branches[1] == 0 || branches[2] == 0 {
		t.Error("not all kinds of stubs are there")
	}
}

// loadsTLS reports whether a function begins with MOVQ runtime.tls_g(SB), R14,
// relative to its address. Those in assembly do on Windows, to get the goroutine
// for the stack check, which other functions have in R14. They get no thunk, and
// need none: hgo never patches assembly.
func loadsTLS(code []byte) bool {
	inst, err := x86asm.Decode(code, 64)
	if err != nil || inst.Op != x86asm.MOV {
		return false
	}
	m, ok := inst.Args[1].(x86asm.Mem)
	return ok && m.Base == x86asm.RIP
}

// checkThunk follows the instructions of a thunk and the jump to it, and returns
// how many branches the stack check has.
func checkThunk(t *testing.T, name string, entry uintptr, o *original, at uintptr, thunk []byte, from uintptr, jump []byte, moved int) (branches int) {
	t.Helper()
	// Where the code b, placed at pc, goes on.
	decode := func(b []byte, pc uintptr) (inst x86asm.Inst, to uintptr) {
		inst, err := x86asm.Decode(b, 64)
		if err != nil {
			t.Fatalf("%s: % x: %v", name, b, err)
		}
		if rel, ok := inst.Args[0].(x86asm.Rel); ok {
			to = pc + uintptr(inst.Len) + uintptr(rel)
		}
		return inst, to
	}
	call, more := decode(o.code[from-entry:], from)
	if call.Op != x86asm.CALL || from+uintptr(call.Len) != o.stub.lo {
		t.Fatalf("%s: %v at %#x, not the call before %#x", name, call, from, o.stub.lo)
	}
	first, to := decode(jump, from)
	if first.Op != x86asm.JMP || to != at || first.Len != call.Len {
		t.Errorf("%s: the stub has %v to %#x, want a jump to %#x", name, first, to, at)
	}
	if second, to := decode(jump[first.Len:], o.stub.lo); second.Op != x86asm.JMP || to != from || first.Len+second.Len != len(jump) || o.stub.lo+uintptr(second.Len) > o.stub.hi {
		t.Errorf("%s: behind the call is %v to %#x, want a jump to %#x", name, second, to, from)
	}
	// The same instructions, then the jump back.
	var tos []uintptr
	old, off := 0, 0
	for old < moved {
		a, _ := decode(o.code[old:], entry+uintptr(old))
		b, to := decode(thunk[off:], at+uintptr(off))
		if a.Op != b.Op || to == 0 && a.String() != b.String() {
			t.Errorf("%s: %v became %v", name, a, b)
		}
		if to != 0 {
			tos = append(tos, to)
		}
		old, off = old+a.Len, off+b.Len
	}
	back, to := decode(thunk[off:], at+uintptr(off))
	if back.Op != x86asm.JMP || to != entry+uintptr(moved) {
		t.Errorf("%s: %v to %#x, want a jump to %#x", name, back, to, entry+uintptr(moved))
	}
	off += back.Len
	for _, to := range tos {
		if to != at+uintptr(off) {
			t.Errorf("%s: the check branches to %#x, want %#x", name, to, at+uintptr(off))
		}
	}
	// No branch behind these leads to the stub.
	for pc := old; pc < int(o.stub.start-entry); {
		inst, to := decode(o.code[pc:], entry+uintptr(pc))
		if to == o.stub.start {
			t.Errorf("%s: %v at %#x leads to the stub still", name, inst, pc)
		}
		if pc += inst.Len; pc > moved+32 {
			break // the check is at the start
		}
	}
	// Then the work of the call.
	push, _ := decode(thunk[off:], 0)
	mem, _ := push.Args[0].(x86asm.Mem)
	off += push.Len
	jmp, to := decode(thunk[off:], at+uintptr(off))
	if where := off + int(mem.Disp); push.Op != x86asm.PUSH || mem.Base != x86asm.RIP || where != len(thunk)-8 ||
		uintptr(binary.LittleEndian.Uint64(thunk[where:])) != o.stub.lo {
		t.Errorf("%s: %v in % x, want a push of %#x", name, push, thunk, o.stub.lo)
	}
	if jmp.Op != x86asm.JMP || to != more {
		t.Errorf("%s: %v to %#x, want a jump to %#x", name, jmp, to, more)
	}
	return len(tos)
}
