package diff

import (
	"bytes"
	"encoding/binary"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A variable whose initial value the compiler laid out in the object, before
// and after an edit, can get the new one in the running program: the agent
// copies it there, if the variable still holds the old one. For that it needs
// the old value as it is in memory: the variable, and the data the compiler
// made for it (pkg..stmp_N, string literals) that it points to. Everything
// else it can point to has a name (another variable, a type, a function), and
// the agent knows where that is in the program.

// Value is a variable whose initial value changed.
type Value struct {
	proto.Value
	// data is what the compiler made for the new value, besides strings and
	// functions. Code can refer to it instead of the variable: that which
	// computes some of the elements of a literal does.
	data []string
	typ  string // the symbol of its type
	// shared means that something shrinks in an object that the variable has a
	// pointer to: any code can have that pointer.
	shared bool
	// moved means that a slice in it gets a new array.
	moved bool
}

// maxImage limits the size of an old value. It is sent to the agent, and
// compared while the program is stopped.
const maxImage = 8 << 20

var errNoImage = errors.New("not laid out by the compiler")

// valueChange describes how the initial value of the variable name changed
// between two objects. ok is false if one of the values can't be compared or
// set.
func valueChange(old, new *hasher, name string) (v Value, ok bool) {
	was, now := old.syms[name], new.syms[name]
	if was == nil || !isVariable(was) || !isVariable(now) || now.Size == 0 {
		return Value{}, false
	}
	oi, err := old.image(was)
	if err != nil {
		return Value{}, false
	}
	ni, err := new.image(now)
	if err != nil {
		return Value{}, false
	}
	keep(oi, ni, 0, 0)
	// An object that is written in place may be another variable's too, as
	// after var b = a. That one has to be so in the new code as well.
	if len(oi.written) > 0 {
		was, is := old.holders(), new.holders()
		for i, s := range oi.written {
			if !slices.Equal(was[s], is[ni.written[i]]) {
				return Value{}, false
			}
		}
	}
	v.Name, v.Old, v.data, v.typ = name, oi.blocks, ni.data, now.Type
	v.Shrinks, v.shared = shrinks(oi, ni)
	v.moved = oi.moved(0)
	return v, true
}

// Shared reports whether something gets shorter in an object that the variable
// only has a pointer to.
func (v Value) Shared() bool { return v.shared }

// Moved reports whether a slice in the variable gets a new array. Code that has
// a pointer to an element goes on with the old one.
func (v Value) Moved() bool { return v.moved }

// keep sets Keep in the pointers of block o of the old value, for which n is
// the block in the new one, and in the objects they point to. The array of a
// slice is kept only if nothing in it changes. Otherwise there is a new one: a
// loop over the slice must not get rows of both.
func keep(old, new *image, o, n int) {
	was, at := refsAt(old.blocks[o]), refsAt(new.blocks[n])
	refs := old.blocks[o].Refs
	for i, r := range refs {
		nw, ok := at[r.Off]
		if !ok || r.Block == 0 || nw.Block == 0 || r.Add != nw.Add {
			continue
		}
		switch t := old.objects[r.Block]; {
		case t != "" && t == new.objects[nw.Block]:
		case old.arrays[r.Block] && new.arrays[nw.Block] && sameSlice(old, new, o, n, r):
		default:
			continue
		}
		if before := was[r.Off-8]; isTypeRef(before) && !isPointer(before) {
			continue
		}
		refs[i].Keep = true
		if refs[i].Same = sameBlocks(old, new, r.Block, nw.Block); !refs[i].Same {
			old.written, new.written = append(old.written, old.names[r.Block]), append(new.written, new.names[nw.Block])
		}
		keep(old, new, r.Block, nw.Block)
	}
}

// holders returns, for the data the compiler made, which variables point to it,
// directly or not.
func (x *hasher) holders() map[string][]string {
	out := map[string][]string{}
	for _, v := range slices.Sorted(maps.Keys(x.syms)) {
		if strings.HasPrefix(v, x.local) || !isVariable(x.syms[v]) {
			continue
		}
		var visit func(name string)
		visit = func(name string) {
			for _, r := range x.syms[name].Reloc {
				if h := out[r.SymName]; strings.HasPrefix(r.SymName, x.local) && x.followed(r.SymName) && (len(h) == 0 || h[len(h)-1] != v) {
					out[r.SymName] = append(h, v)
					visit(r.SymName)
				}
			}
		}
		visit(v)
	}
	return out
}

// moved reports whether a slice that block i points to, directly or not, gets
// a new array.
func (im *image) moved(i int) bool {
	return slices.ContainsFunc(im.blocks[i].Refs, func(r proto.Ref) bool {
		if r.Block == 0 || r.Same {
			return false
		}
		return im.arrays[r.Block] && len(im.blocks[r.Block].Data) > 0 && !r.Keep || im.moved(r.Block)
	})
}

// sameSlice reports whether the slice whose pointer is r, in block o of the old
// value and block n of the new, has the same length, capacity and elements.
// Functions in them are the same if their names are.
func sameSlice(old, new *image, o, n int, r proto.Ref) bool {
	a, b := old.blocks[o].Data, new.blocks[n].Data
	return r.Off+24 <= len(a) && r.Off+24 <= len(b) && bytes.Equal(a[r.Off+8:r.Off+24], b[r.Off+8:r.Off+24]) &&
		sameNames(old, new, r.Block, refsAt(new.blocks[n])[r.Off].Block)
}

// sameBlocks reports whether block o of the old value and block n of the new
// have the same contents, with all they point to. With a function in them they
// don't: its code may be another.
func sameBlocks(old, new *image, o, n int) bool {
	return sameNames(old, new, o, n) && !old.hasFunc(o)
}

func (im *image) hasFunc(i int) bool {
	return slices.ContainsFunc(im.blocks[i].Refs, func(r proto.Ref) bool {
		return r.Func != "" || r.Block != 0 && im.hasFunc(r.Block)
	})
}

// sameNames is sameBlocks, but compares functions by name.
func sameNames(old, new *image, o, n int) bool {
	a, b := old.blocks[o], new.blocks[n]
	return old.objects[o] == new.objects[n] && bytes.Equal(a.Data, b.Data) && slices.EqualFunc(a.Refs, b.Refs, func(r, q proto.Ref) bool {
		if r.Block != 0 && q.Block != 0 && !sameNames(old, new, r.Block, q.Block) || (r.Block == 0) != (q.Block == 0) {
			return false
		}
		r.Block, q.Block, r.Keep, r.Same = 0, 0, false, false
		return r == q
	})
}

// isVariable reports whether s is a variable of the source, in memory that can
// be written.
func isVariable(s *obj.ObjSymbol) bool {
	switch s.Kind {
	case symkind.SDATA, symkind.SNOPTRDATA, symkind.SBSS, symkind.SNOPTRBSS:
		return s.Type != ""
	}
	return false
}

// image is a value as the compiler laid it out.
type image struct {
	blocks  []proto.Block
	objects []string // the types of those that are not a string or the array of a slice; else ""
	arrays  []bool   // which are the array of a slice
	names   []string // their symbols
	written []string // the symbols of the blocks to Keep that change
	data    []string // the names of the blocks, without the variable and strings
	size    int
}

func (x *hasher) image(s *obj.ObjSymbol) (*image, error) {
	im := &image{}
	return im, x.addBlock(im, s, false, map[string]bool{})
}

// isArray reports whether t, which r in s points to, is the array of a slice.
// Until Go 1.27 the type of such an array has a name of its own, except in
// []byte("x"). Later it is that of any array, but the pointer to it is followed
// by the length and the capacity. An array that code has a pointer to counts as
// one of a slice too if two numbers after the pointer happen to say so.
func isArray(s, t *obj.ObjSymbol, r obj.Reloc) bool {
	if strings.HasPrefix(t.Type, "type:noalg.[") || strings.Contains(t.Name, "..gobytes.") {
		return true
	}
	n, _, _ := strings.Cut(strings.TrimPrefix(t.Type, "type:["), "]")
	size, err := strconv.ParseUint(n, 10, 64)
	if err != nil || !strings.HasPrefix(t.Type, "type:[") || r.Add != 0 || r.Offset+24 > len(s.Data) {
		return false
	}
	return binary.LittleEndian.Uint64(s.Data[r.Offset+8:]) == size && binary.LittleEndian.Uint64(s.Data[r.Offset+16:]) == size
}

// addBlock appends s to im, and then what s points to. array means that it is
// the array of a slice. within are the symbols it is part of.
func (x *hasher) addBlock(im *image, s *obj.ObjSymbol, array bool, within map[string]bool) error {
	if within[s.Name] || im.size+len(s.Data) > maxImage {
		return errNoImage
	}
	within[s.Name] = true
	defer delete(within, s.Name)
	i := len(im.blocks)
	im.size += len(s.Data)
	im.blocks = append(im.blocks, proto.Block{Data: s.Data})
	object := s.Type
	if array {
		object = ""
	}
	im.objects, im.arrays, im.names = append(im.objects, object), append(im.arrays, array), append(im.names, s.Name)
	var refs []proto.Ref
	for _, r := range s.Reloc {
		if r.Size == 0 { // tells the linker something
			continue
		}
		if r.Type != reloctype.R_ADDR && r.Type != reloctype.R_WEAKADDR || r.Size != 8 || r.Offset%8 != 0 || r.Offset+8 > len(s.Data) {
			return errNoImage
		}
		ref := proto.Ref{Off: r.Offset, Add: r.Add}
		t := x.syms[r.SymName]
		fn, isFunc := strings.CutSuffix(r.SymName, "·f")
		switch {
		case r.SymName == "":
			return errNoImage
		case isFunc:
			if r.Add != 0 {
				return errNoImage
			}
			ref.Func = fn
		case x.followed(r.SymName) && !strings.HasPrefix(r.SymName, "go:itab."):
			ref.Block = len(im.blocks)
			if !strings.HasPrefix(r.SymName, "go:") {
				im.data = append(im.data, r.SymName)
			}
			if err := x.addBlock(im, t, isArray(s, t, r), within); err != nil {
				return err
			}
		default:
			ref.Sym = r.SymName
		}
		refs = append(refs, ref)
	}
	slices.SortFunc(refs, func(a, b proto.Ref) int { return a.Off - b.Off })
	im.blocks[i].Refs = refs
	return nil
}

// shrinks reports whether code that looked at the old value may find less in
// the new one: a string or a slice that is shorter, a pointer that is gone, or
// another type in an interface. shared is as in Value.
func shrinks(old, new *image) (less, shared bool) {
	// visit looks at a block of the old value and at the one in its place.
	var visit func(o, n int, kept bool)
	visit = func(o, n int, kept bool) {
		was, is := old.blocks[o].Data, new.blocks[n].Data
		at := refsAt(new.blocks[n])
		for _, r := range old.blocks[o].Refs {
			if r.Off+8 > len(is) {
				break // of an element that is gone: the length tells
			}
			nw, ok := at[r.Off]
			if !ok || isTypeRef(r) && r != nw || old.hasLength(r) && r.Off+16 <= len(is) && lengthAfter(r, is) < lengthAfter(r, was) {
				less, shared = true, shared || kept
			}
			if r.Block != 0 && nw.Block != 0 {
				visit(r.Block, nw.Block, kept || r.Keep)
			}
		}
	}
	visit(0, 0, false)
	return less, shared
}

// hasLength reports whether a length may follow the pointer r: that of a string
// or a slice. A slice can be a part of a variable, and then the object does not
// tell it from a pointer: any number after it counts as its length.
func (im *image) hasLength(r proto.Ref) bool {
	return r.Block != 0 && im.objects[r.Block] == "" || r.Sym != "" && !isTypeRef(r)
}

// lengthAfter is the word after the pointer r in a block, 0 if there is none.
func lengthAfter(r proto.Ref, data []byte) uint64 {
	if r.Off+16 > len(data) {
		return 0
	}
	return binary.LittleEndian.Uint64(data[r.Off+8:])
}

func refsAt(b proto.Block) map[int]proto.Ref {
	m := make(map[int]proto.Ref, len(b.Refs))
	for _, r := range b.Refs {
		m[r.Off] = r
	}
	return m
}

// isTypeRef reports whether r is the type in an interface. What the interface
// holds comes after it.
func isTypeRef(r proto.Ref) bool {
	return strings.HasPrefix(r.Sym, "type:") || strings.HasPrefix(r.Sym, "go:itab.")
}

// isPointer reports whether that is a pointer type. Of other types, the
// interface has a pointer to a copy that nothing changes.
func isPointer(r proto.Ref) bool {
	return strings.HasPrefix(r.Sym, "type:*") || strings.HasPrefix(r.Sym, "go:itab.*")
}
