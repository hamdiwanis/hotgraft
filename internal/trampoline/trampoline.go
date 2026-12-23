// Package trampoline redirects calls from one Go function to another by
// overwriting the first instructions of the old function with a jump.
//
// The target function must not be inlined (build with -gcflags=all=-l or
// mark it //go:noinline), and both functions must have the same signature.
package trampoline

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"unsafe"
)

// Patch is an applied redirect. Undo restores the original bytes.
type Patch struct {
	from, to uintptr
	orig     []byte
	mode     string
}

// Info describes the patch: addresses and how the code page was written.
func (p *Patch) Info() string {
	return fmt.Sprintf("%#x -> %#x, %d bytes, %s", p.from, p.to, len(p.orig), p.mode)
}

// Redirect makes every call to from run to instead. from and to must be
// top-level functions (not closures) of the same type.
func Redirect(from, to any) (*Patch, error) {
	fv, tv := reflect.ValueOf(from), reflect.ValueOf(to)
	if fv.Kind() != reflect.Func || tv.Kind() != reflect.Func {
		return nil, errors.New("trampoline: from and to must be functions")
	}
	if fv.Type() != tv.Type() {
		return nil, fmt.Errorf("trampoline: type mismatch: %v vs %v", fv.Type(), tv.Type())
	}
	return RedirectAddr(fv.Pointer(), tv.Pointer())
}

// Check reports whether RedirectAddr(from, to) can be applied, without
// changing anything.
func Check(from, to uintptr) error {
	if from == 0 || to == 0 {
		return errors.New("trampoline: nil code address")
	}
	jmp := jumpTo(from, to)
	if f := runtime.FuncForPC(from); f == nil || f.Entry() != from {
		return fmt.Errorf("trampoline: %#x is not a function entry", from)
	} else if g := runtime.FuncForPC(from + uintptr(len(jmp)) - 1); g == nil || g.Entry() != from {
		return fmt.Errorf("trampoline: %s is shorter than the %d-byte jump", f.Name(), len(jmp))
	}
	return nil
}

// RedirectAddr patches the code at from to jump to to.
func RedirectAddr(from, to uintptr) (*Patch, error) {
	if err := Check(from, to); err != nil {
		return nil, err
	}
	mu.Lock()
	defer mu.Unlock()
	jmp := jumpTo(from, to)
	o := originalOf(from) // before anything is written
	orig := make([]byte, len(jmp))
	copy(orig, code(from, len(jmp)))
	var g guard
	if covers(from, len(jmp)) {
		g.lo, g.hi = from, from+uintptr(len(jmp))
	}
	// A second redirect needs this too: a goroutine may be in the stub since
	// before the first.
	if o.moved == 0 && o.hasStub && needsMore(o.stub, to) && !reroute(from, o, len(jmp)) {
		g.slo, g.shi = o.stub.lo, o.stub.hi
	}
	if o.moved > 0 && len(jmp) > o.moved {
		return nil, errors.New("trampoline: the new version is too far away for a second redirect")
	}
	mode, err := writeCode(from, jmp, g)
	if err != nil {
		return nil, err
	}
	return &Patch{from: from, to: to, orig: orig, mode: mode}, nil
}

// Undo restores the original instructions of the patched function.
func (p *Patch) Undo() error {
	mu.Lock()
	defer mu.Unlock()
	// Only arm64's far jump spans instructions a goroutine can stop between.
	// One in from's stub does no harm: it goes back to the code it came from.
	var g guard
	if runtime.GOARCH == "arm64" && len(p.orig) > 4 {
		g.lo, g.hi = p.from, p.from+uintptr(len(p.orig))
	}
	_, err := writeCode(p.from, p.orig, g)
	return err
}

func addrOf(b []byte) uintptr { return uintptr(unsafe.Pointer(&b[0])) }

func code(addr uintptr, n int) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), n)
}
