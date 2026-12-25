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

// check reports whether the jump jmp can be written at from.
func check(from uintptr, jmp []byte) error {
	if !isEntry(from) {
		return fmt.Errorf("trampoline: %#x is not a function entry", from)
	}
	o := originalOf(from)
	if len(o.code) < len(jmp) {
		return fmt.Errorf("trampoline: the function is shorter than the %d-byte jump", len(jmp))
	}
	return look(from, o.head[:len(jmp)]).err()
}

// Jump is a redirect for RedirectAll.
type Jump struct{ From, To uintptr }

// ErrNotUndone means that a redirect failed and that the ones written before
// it could not be taken back.
var ErrNotUndone = errors.New("undoing the other redirects failed too")

// RedirectAddr patches the code at from to jump to to.
func RedirectAddr(from, to uintptr) (*Patch, error) {
	ps, err := RedirectAll([]Jump{{from, to}})
	if err != nil {
		return nil, err
	}
	return ps[0], nil
}

// RedirectAll patches the code at every From to jump to To, or changes
// nothing. All are checked before any is written. They are written with the
// world stopped once, however many there are: a function that was patched often
// has as many copies to redirect. Only those that a goroutine is in the way of
// take another stop (quiesce.go), and if one can't be written the others are
// taken back.
//
// A debugger's breakpoint in any of them is an ErrBreakpoint, and nothing is
// written. It is compared once more by the instruction that writes: one that
// is set while others are written is not lost either (store.go).
func RedirectAll(js []Jump) ([]*Patch, error) {
	mu.Lock()
	defer mu.Unlock()
	fail := func(from uintptr, err error) ([]*Patch, error) { return nil, &JumpError{from, err} }

	ps := make([]*Patch, len(js))
	// The functions to redirect, each once.
	var fs []*Patch
	var ws []*write
	var olds []*original
	var stubs []*stubWrite
	byFrom := map[uintptr]*Patch{}
	for i, j := range js {
		if j.From == 0 || j.To == 0 {
			return nil, errors.New("trampoline: nil code address")
		}
		if p := byFrom[j.From]; p != nil {
			if p.to != j.To {
				return fail(j.From, errors.New("trampoline: redirected to two functions at once"))
			}
			ps[i] = p
			continue
		}
		jmp := jumpTo(j.From, j.To)
		if err := check(j.From, jmp); err != nil {
			return fail(j.From, err)
		}
		o := originalOf(j.From)
		if o.moved > 0 && len(jmp) > o.moved {
			return fail(j.From, errors.New("trampoline: the new version is too far away for a second redirect"))
		}
		now := o.head[:len(jmp)]
		w := &write{addr: j.From, b: jmp, want: now}
		if !o.hasStub && o.loop < len(jmp) {
			w.g.lo, w.g.hi = j.From, j.From+uintptr(len(o.code))
		} else if covers(o.head, len(jmp)) {
			w.g.lo, w.g.hi = j.From, j.From+uintptr(len(jmp))
		}
		// A second redirect needs this too: a goroutine may be in the stub
		// since before the first.
		if o.moved == 0 && o.hasStub && needsMore(o.stub, j.To) {
			w.g.slo, w.g.shi = o.stub.lo, o.stub.hi // unless it is rerouted
			if r := reroute(j.From, o, len(jmp)); r != nil {
				stubs = append(stubs, r)
			}
		}
		p := &Patch{from: j.From, to: j.To, orig: append([]byte(nil), now...)}
		ps[i], byFrom[j.From] = p, p
		fs, ws, olds = append(fs, p), append(ws, w), append(olds, o)
	}

	writeStubs(stubs)
	for i, o := range olds {
		if o.moved > 0 {
			ws[i].g.slo, ws[i].g.shi = 0, 0
		}
	}
	mode, err := redirectCode(ws)
	if err != nil {
		var written []*Patch
		at := -1 // which was in the way
		for i, w := range ws {
			if w.done {
				written = append(written, fs[i])
			} else if at < 0 || look(ws[at].addr, ws[at].want) == fine && look(w.addr, w.want) != fine {
				at = i
			}
		}
		if uerr := undo(written); uerr != nil {
			err = fmt.Errorf("%w; %w: %v", err, ErrNotUndone, uerr)
		}
		return fail(fs[at].from, err)
	}
	for _, p := range fs {
		p.mode = mode
	}
	return ps, nil
}

// Undo restores the original instructions of the patched function.
func (p *Patch) Undo() error {
	mu.Lock()
	defer mu.Unlock()
	return undo([]*Patch{p})
}

func undo(ps []*Patch) error {
	if len(ps) == 0 {
		return nil
	}
	ws := make([]*write, len(ps))
	for i, p := range ps {
		ws[i] = &write{addr: p.from, b: p.orig, want: originalOf(p.from).head[:len(p.orig)]}
		// Only arm64's far jump spans instructions a goroutine can stop
		// between. One in from's stub does no harm: it goes back to the code
		// it came from.
		if runtime.GOARCH == "arm64" && len(p.orig) > 4 {
			ws[i].g.lo, ws[i].g.hi = p.from, p.from+uintptr(len(p.orig))
		}
	}
	_, err := redirectCode(ws)
	return err
}

// redirectCode is writeCode for the start of functions: original.head follows.
func redirectCode(ws []*write) (string, error) {
	mode, err := writeCode(ws)
	for _, w := range ws {
		if w.done {
			copy(w.want, w.b)
		}
	}
	return mode, err
}

func addrOf(b []byte) uintptr { return uintptr(unsafe.Pointer(&b[0])) }

func code(addr uintptr, n int) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(addr)), n)
}
