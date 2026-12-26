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
	"unsafe"
)

// Patch is an applied redirect. Undo restores the original bytes.
type Patch struct {
	from, to uintptr
	at       uintptr // where the jump is, in from
	orig     []byte
	thunk    pages // that the jump before it led to
	mode     string
}

// Info describes the patch: addresses and how the code page was written.
func (p *Patch) Info() string {
	return fmt.Sprintf("%#x -> %#x, %d bytes, %s", p.at, p.to, len(p.orig), p.mode)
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

// check reports whether a jump to to can be written into the function at from.
func check(from, to uintptr) error {
	if !isEntry(from) {
		return fmt.Errorf("trampoline: %#x is not a function entry", from)
	}
	o := originalOf(from)
	n := len(jumpTo(from, to))
	if o.undo != nil || o.hide.mask != 0 {
		n = int(o.hide.size()) // to a thunk nearby
	}
	if n == 0 {
		return ErrTooFar
	}
	if len(o.code) < o.at+n {
		return fmt.Errorf("trampoline: the function is shorter than the %d-byte jump", n)
	}
	return look(from+uintptr(o.at), o.head[o.at:][:n]).err()
}

// Jump is a redirect for RedirectAll.
type Jump struct{ From, To uintptr }

// ErrNotUndone means that a redirect failed and that the ones written before
// it could not be taken back.
var ErrNotUndone = errors.New("undoing the other redirects failed too")

// ErrTooFar means that no jump leads from the old function to the new one:
// arm64's reaches 128 MiB.
var ErrTooFar = errors.New("trampoline: the new version is too far away for a jump")

// RedirectAddr patches the code at from to jump to to.
func RedirectAddr(from, to uintptr) (*Patch, error) {
	ps, err := RedirectAll([]Jump{{from, to}})
	if err != nil {
		return nil, err
	}
	return ps[0], nil
}

// RedirectAll patches the code at every From to jump to To, or changes
// nothing. All are checked before any is written. They are written in one stop
// of the world, however many there are, so no goroutine sees some of them
// without the others. If one is in the way of any, all wait for another stop
// (quiesce.go).
//
// A debugger's breakpoint in any of them is an ErrBreakpoint, and nothing is
// written. It is compared once more by the instruction that writes: one that
// is set while others are written is not lost either (store.go).
//
// The values vs are written in the same stop, after the jumps (values.go). A
// *ValueError tells that one of them couldn't be, and nothing was. After any
// other error all variables are as they were too.
func RedirectAll(js []Jump, vs ...Value) ([]*Patch, error) {
	mu.Lock()
	defer mu.Unlock()
	return redirectAll(js, vs, redirectCode)
}

// redirectAll makes the redirects with writeAll: redirectCode, or what uses it.
func redirectAll(js []Jump, vs []Value, writeAll func(ws []*write) (string, error)) ([]*Patch, error) {
	fail := func(from uintptr, err error) ([]*Patch, error) { return nil, &JumpError{from, err} }

	for _, j := range js {
		if j.From == 0 || j.To == 0 {
			return nil, errors.New("trampoline: nil code address")
		}
		if err := check(j.From, j.To); err != nil {
			return fail(j.From, err)
		}
	}
	ps := make([]*Patch, len(js))
	// The functions to redirect, each once.
	var fs []*Patch
	var ws []*write
	var olds []*original
	var stubs []*stubWrite
	var frames []*write // the thunks of jumps behind a frame (frame_amd64.go), and of hidden ones
	type frame struct {
		undo string
		to   uintptr
	}
	thunkOf := map[frame]uintptr{} // copies of a function share one
	byFrom := map[uintptr]*Patch{}
	for i, j := range js {
		if p := byFrom[j.From]; p != nil {
			if p.to != j.To {
				return fail(j.From, errors.New("trampoline: redirected to two functions at once"))
			}
			ps[i] = p
			continue
		}
		o := originalOf(j.From)
		at, to, hide := j.From+uintptr(o.at), j.To, o.hide
		var thunk pages
		if hide.mask != 0 {
			if thunk = o.land(at, len(o.undo)+int(hiding{}.size())); thunk.size == 0 {
				hide = hiding{} // no room: only a breakpoint is a danger then
			}
		}
		if thunk.size != 0 {
			w := &write{addr: thunk.start, b: append(append([]byte(nil), o.undo...), jumpTo(thunk.start+uintptr(len(o.undo)), j.To)...)}
			if len(w.b) > int(thunk.size) {
				return fail(j.From, errors.New("trampoline: the thunk is too far away"))
			}
			frames = append(frames, w)
			to = thunk.start
		} else if o.undo != nil {
			f := frame{string(o.undo), j.To}
			if thunkOf[f] == 0 {
				space, err := thunkSpace()
				if err != nil {
					return fail(j.From, err)
				}
				thunk := append([]byte(nil), o.undo...)
				frames = append(frames, useThunk(append(thunk, jumpTo(space+uintptr(len(thunk)), j.To)...)))
				thunkOf[f] = space
			}
			to = thunkOf[f]
		}
		jmp := hide.jump(at, to)
		if to != j.To && len(jmp) != int(hide.size()) {
			return fail(j.From, errors.New("trampoline: the thunk is too far away"))
		}
		if o.moved > 0 && len(jmp) > o.moved {
			return fail(j.From, errors.New("trampoline: the new version is too far away for a second redirect"))
		}
		now := o.head[o.at:][:len(jmp)]
		w := &write{addr: at, b: jmp, want: now, g: o.guard(j.From, len(jmp)), all: true}
		// A second redirect needs this too: a goroutine may be in the stub
		// since before the first.
		if o.moved == 0 && o.hasStub && needsMore(o.stub, j.To) {
			w.g.slo, w.g.shi = o.stub.lo, o.stub.hi // unless it is rerouted
			if r := reroute(j.From, o, len(jmp)); r != nil {
				stubs = append(stubs, r)
			}
		}
		p := &Patch{from: j.From, to: j.To, at: at, orig: append([]byte(nil), now...), thunk: thunk}
		ps[i], byFrom[j.From] = p, p
		fs, ws, olds = append(fs, p), append(ws, w), append(olds, o)
	}

	writeStubs(stubs)
	for i, o := range olds {
		if o.moved > 0 {
			ws[i].g.slo, ws[i].g.shi = 0, 0
		}
	}
	setValues(vs)
	mode, err := writeAll(append(frames, ws...))
	setValues(nil)
	in, ve := (*StillInError)(nil), (*ValueError)(nil)
	if errors.As(err, &in) || errors.As(err, &ve) {
		return nil, err
	}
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
	for i, p := range fs {
		p.mode = mode
		p.thunk, olds[i].thunk = olds[i].thunk, p.thunk
	}
	return ps, nil
}

// Undo restores the original instructions of the patched function.
func (p *Patch) Undo() error {
	mu.Lock()
	defer mu.Unlock()
	err := undo([]*Patch{p})
	if err == nil {
		originalOf(p.from).thunk = p.thunk
	}
	return err
}

func undo(ps []*Patch) error {
	if len(ps) == 0 {
		return nil
	}
	ws := make([]*write, len(ps))
	for i, p := range ps {
		ws[i] = &write{addr: p.at, b: p.orig, want: originalOf(p.from).head[p.at-p.from:][:len(p.orig)], all: true}
		// The jump is one instruction, so no goroutine is inside it. One in
		// from's stub does no harm: it goes back to the code it came from.
	}
	_, err := redirectCode(ws)
	return err
}

// redirectCode is writeCode for the start of functions: original.head follows.
// There can be values to set only.
func redirectCode(ws []*write) (string, error) {
	if len(ws) == 0 {
		return "", whenQuiet(nil, func() verdict { return fine })
	}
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
