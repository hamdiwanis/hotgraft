// Package trampoline redirects calls from one Go function to another by
// overwriting the first instructions of the old function with a jump.
//
// It is the week-1 piece of the feasibility spike: the target function must
// not be inlined (build with -gcflags=all=-l or mark it //go:noinline), and
// both functions must have the same signature.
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

// RedirectAddr patches the code at from to jump to to.
func RedirectAddr(from, to uintptr) (*Patch, error) {
	if from == 0 || to == 0 {
		return nil, errors.New("trampoline: nil code address")
	}
	jmp := jumpTo(from, to)
	if f := runtime.FuncForPC(from); f == nil || f.Entry() != from {
		return nil, fmt.Errorf("trampoline: %#x is not a function entry", from)
	} else if g := runtime.FuncForPC(from + uintptr(len(jmp)) - 1); g == nil || g.Entry() != from {
		return nil, fmt.Errorf("trampoline: %s is shorter than the %d-byte jump", f.Name(), len(jmp))
	}
	orig := make([]byte, len(jmp))
	copy(orig, code(from, len(jmp)))
	mode, err := writeCode(from, jmp)
	if err != nil {
		return nil, err
	}
	return &Patch{from: from, to: to, orig: orig, mode: mode}, nil
}

// Undo restores the original instructions of the patched function.
func (p *Patch) Undo() error {
	_, err := writeCode(p.from, p.orig)
	return err
}

func code(addr uintptr, n int) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), n)
}
