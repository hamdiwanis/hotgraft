package agent

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// A variable whose initial value changed in the source gets the new one if it
// still holds the old one: all of it, with what the compiler made for it to
// point to. The new value is loaded as data of the patch's module, and copied
// into the variable while the world is stopped (internal/trampoline/values.go).
// What it points to stays in the module, but for objects that the old value has
// a pointer to as well: those get their new contents where they are, since the
// program may have copied the pointer. A slice whose elements are the same keeps
// its array.

var (
	// given are the modules that variables have their value, or parts of it,
	// from: those that an earlier patch added or set. The others have it from
	// the binary.
	given = map[string][]*goloader.CodeModule{}
	// hostData are the parts of the binary's image that hold data, read once.
	hostData [][2]uintptr
)

// variable returns the address of a variable, 0 if the program does not have
// it: the linker left it out, or no patch used it yet.
func variable(name string) uintptr {
	if p, ok := hostSyms[name]; ok {
		return p
	}
	return shared[name]
}

// errUnknown means that the program's memory can't be compared with a value.
var errUnknown = errors.New("unknown symbol in the old value")

// newValue is a variable to set.
type newValue struct {
	name    string
	old     *old
	shrinks bool
	copies  [][2]uintptr // where its new contents are in the module
}

// old is what a variable should hold, prepared for a comparison that may not
// allocate.
type old struct {
	blocks []block
	at     []uintptr // where the blocks are, as found on the way
	known  [][2]uintptr
}

type block struct {
	data []byte
	refs []ref
}

// ref is a pointer: to a block, to a function value whose code is one of
// funcs, or to one of the addresses in is.
type ref struct {
	off       uintptr
	block     int
	add       uintptr
	keep      bool    // proto.Ref.Keep
	same      bool    // proto.Ref.Same
	pin       uintptr // the only address that is right, once known
	funcs, is []uintptr
}

// oldValue prepares the comparison of the variable at addr with v.Old. types is
// from goloader.HostTypes.
func oldValue(v proto.Value, addr uintptr, types func(name string) uintptr) (*old, error) {
	if len(v.Old) == 0 {
		return nil, errUnknown
	}
	known, err := imageOf(v.Name)
	if err != nil {
		return nil, err
	}
	o := &old{blocks: make([]block, len(v.Old)), at: make([]uintptr, len(v.Old)), known: known}
	o.at[0] = addr
	for i, b := range v.Old {
		refs := make([]ref, 0, len(b.Refs))
		for _, r := range b.Refs {
			if r.Off < 0 || r.Off+8 > len(b.Data) {
				return nil, errUnknown
			}
			p := ref{off: uintptr(r.Off), block: r.Block, add: uintptr(r.Add), keep: r.Keep, same: r.Same}
			switch {
			case r.Func != "":
				if a, ok := hostSyms[r.Func]; ok && !moved[r.Func] {
					p.funcs = append(p.funcs, a)
				}
				p.funcs = append(p.funcs, loadedFuncs[r.Func]...)
				if len(p.funcs) == 0 {
					return nil, fmt.Errorf("%w: %s", errUnknown, r.Func)
				}
			case r.Sym != "":
				for _, a := range []uintptr{hostSyms[r.Sym], shared[r.Sym], types(r.Sym)} {
					if a != 0 && !slices.Contains(p.is, a+p.add) {
						p.is = append(p.is, a+p.add)
					}
				}
				if len(p.is) == 0 {
					return nil, fmt.Errorf("%w: %s", errUnknown, r.Sym)
				}
			case r.Block <= i || r.Block >= len(v.Old):
				return nil, errUnknown
			}
			refs = append(refs, p)
		}
		o.blocks[i] = block{b.Data, refs}
	}
	return o, nil
}

// imageOf returns the memory that the value of a variable can be in: data of the
// binary, and of the modules that have it.
func imageOf(name string) ([][2]uintptr, error) {
	if hostData == nil {
		data, err := goloader.HostData(hostSyms)
		if err != nil {
			return nil, err
		}
		hostData = data
	}
	known := slices.Clone(hostData)
	for _, mod := range given[name] {
		start, end := mod.Data()
		known = append(known, [2]uintptr{start, end})
	}
	slices.SortFunc(known, func(a, b [2]uintptr) int { return cmp.Compare(a[0], b[0]) })
	return known, nil
}

// has reports whether n bytes at p are memory that the variable's value may
// be in: data of the binary, or of the module that has the value. The program
// may have put anything else there, and then the pointer is not followed.
func (o *old) has(p, n uintptr) bool {
	i, j := 0, len(o.known)
	for i < j {
		if m := int(uint(i+j) >> 1); o.known[m][0] <= p {
			i = m + 1
		} else {
			j = m
		}
	}
	return i > 0 && p+n <= o.known[i-1][1] && p+n >= p
}

// holds compares. It runs while the world is stopped, and does not allocate.
func (o *old) holds() bool {
	for i := range o.blocks {
		b, p := &o.blocks[i], o.at[i]
		n := uintptr(len(b.data))
		if i > 0 && !o.has(p, n) {
			return false
		}
		mem, from := unsafe.Slice((*byte)(unsafe.Pointer(p)), n), uintptr(0)
		for j := range b.refs {
			r := &b.refs[j]
			if !bytes.Equal(mem[from:r.off], b.data[from:r.off]) {
				return false
			}
			from = r.off + 8
			w := *(*uintptr)(unsafe.Pointer(p + r.off))
			switch {
			case r.funcs != nil:
				if !o.has(w, 8) || !contains(r.funcs, *(*uintptr)(unsafe.Pointer(w))) {
					return false
				}
			case r.is != nil:
				if !contains(r.is, w) {
					return false
				}
			case r.pin != 0 && w != r.pin:
				return false
			default:
				o.at[r.block] = w - r.add
			}
		}
		if !bytes.Equal(mem[from:], b.data[from:]) {
			return false
		}
	}
	return true
}

func contains(list []uintptr, p uintptr) bool {
	for _, x := range list {
		if x == p {
			return true
		}
	}
	return false
}

// place returns what to write so that the variable has its new value from mod.
func (v *newValue) place(mod *goloader.CodeModule) ([]trampoline.Value, error) {
	o := v.old
	from := make([]uintptr, len(o.blocks)) // the new contents of a block that is written
	if from[0] = mod.Values[v.name]; from[0] == 0 {
		return nil, fmt.Errorf("%s: missing from loaded module", v.name)
	}
	// This finds out where the blocks are. The program runs, so it is done
	// again before anything is written.
	if !o.holds() {
		return nil, &trampoline.ValueError{Name: v.name}
	}
	var vs []trampoline.Value
	for i, b := range o.blocks {
		if from[i] == 0 {
			continue
		}
		for j := range b.refs {
			if r := &b.refs[j]; r.keep {
				p := (*uintptr)(unsafe.Pointer(from[i] + r.off))
				if !r.same {
					from[r.block] = *p - r.add
				}
				r.pin = o.at[r.block] + r.add
				*p = r.pin
			}
		}
		v.copies = append(v.copies, [2]uintptr{from[i], from[i] + uintptr(len(b.data))})
		w := trampoline.Value{Name: v.name, Addr: o.at[i], New: from[i], Size: uintptr(len(b.data)), Shrinks: v.shrinks}
		if bytes.Equal(unsafe.Slice((*byte)(unsafe.Pointer(w.Addr)), w.Size), unsafe.Slice((*byte)(unsafe.Pointer(w.New)), w.Size)) {
			w.Size = 0
		}
		if i == 0 {
			w.Holds = o.holds
		}
		if i == 0 || w.Size > 0 {
			vs = append(vs, w)
		}
	}
	return vs, nil
}

// record notes that the variable has its value from mod now.
func (v *newValue) record(mod *goloader.CodeModule) {
	if !slices.ContainsFunc(v.old.blocks[0].refs, func(r ref) bool { return r.keep }) {
		given[v.name] = nil // nothing of the old value is left
	}
	given[v.name] = append(slices.Clip(given[v.name]), mod)
	copies = append(copies, v.copies...)
}

// copies are the parts of modules that were copied to variables. Only the agent
// knows of them, so what they point to is not in use because of them.
var copies [][2]uintptr

// prepareValues returns those of asked that are for variables that the program
// has.
func prepareValues(asked []proto.Value) ([]*newValue, error) {
	var vs []*newValue
	types := goloader.HostTypes(shared)
	for _, v := range asked {
		addr := variable(v.Name)
		if addr == 0 {
			continue // code that uses it will load it with its new value
		}
		o, err := oldValue(v, addr, types)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", v.Name, err)
		}
		vs = append(vs, &newValue{name: v.Name, old: o, shrinks: v.Shrinks})
	}
	return vs, nil
}

// valueFailure says why the values were not written, for the reasons of a
// restart, if err is a trampoline.ValueError. embeds are those of variables with
// embedded files.
func valueFailure(err error, embeds []*newEmbed) error {
	var ve *trampoline.ValueError
	if !errors.As(err, &ve) {
		return err
	}
	embed := slices.ContainsFunc(embeds, func(e *newEmbed) bool { return e.Name == ve.Name })
	switch {
	case embed && ve.Func == "":
		return embedFailure(ve.Name, errEmbedChanged)
	case embed:
		return embedFailure(ve.Name, errors.New(ve.Func+" was using the variable all the time"))
	case ve.Func == "":
		return errors.New("initial value changed, but the program had changed the variable: " + ve.Name)
	}
	return errors.New("initial value changed, but " + ve.Func + " was using the variable all the time: " + ve.Name)
}

// isInitClosure reports whether name is a function literal in the initial
// value of a variable, or in one of those. Like other closures, they are
// numbered by position.
func isInitClosure(name, prefix string) bool {
	return strings.HasPrefix(name, prefix+".init.func") || strings.HasPrefix(name, prefix+".init-range")
}
