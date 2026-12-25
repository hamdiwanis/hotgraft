package trampoline

import (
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
