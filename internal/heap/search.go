package heap

import (
	"reflect"
	"slices"
	"strings"
	"unsafe"
)

// Search looks for what is left of struct types that an edit changes. It runs
// while the world is stopped, right before the new code takes effect, so it
// allocates nothing then.
//
// Values on the heap are found by their type. Those on stacks are not looked
// for here: hgo knows from the source which functions can have one, and no
// goroutine may be in those (proto.Request.Left). But see nameless.
//
// Besides values, there is what other code has found out about a type with
// reflect, as encoding/json does: where the fields are, and their tags. Such a
// cache has to say which type it is about, so what refers to the type counts as
// one. The caches of the standard library are emptied before.
type Search struct {
	values bool
	types  []Type // the changed ones
	about  []Type // the same and what is made of them
	lo, hi Type   // of about
	data   [][2]uintptr
	own    []Type // types whose values are the agent's
	beside []Type // what is next to one of these in a value is no matter
	seen   [1 << 14]known

	hchan    uintptr // the type of channels, if their buffer can have pointers
	elemType uintptr // the offset of runtime.hchan.elemtype

	// Closures are the entries of functions, sorted. A closure on the heap that
	// runs one counts.
	Closures []uintptr

	Skip [][2]uintptr // parts of the heap that say nothing: lists of all types

	// What was found: values of a type, or if there are none, something that is
	// about one, at At. In is the type of what that is in, 0 if it is a variable
	// or not known, or the type of channels if it is one for values of Type.
	Type    Type
	Count   int
	About   bool
	In      Type
	At      uintptr
	Closure uintptr // the entry of one of Closures, 0 if there was none
	Busy    bool    // a goroutine was allocating, or using reflect with one of the types
}

// Type is the address of a type's descriptor. The search passes over values
// that have a Type in them: they are the agent's own.
type Type uintptr

// known remembers what a type has in it.
type known struct {
	typ        Type
	value, own bool
}

// rtype, and what follows, mirror types of internal/abi.
type rtype struct {
	size, ptrBytes uintptr
	hash           uint32
	tflag          uint8
	align          uint8
	fieldAlign     uint8
	kind           uint8
	equal          uintptr
	gcData         uintptr
	str, ptrToThis int32
}

type structType struct {
	rtype
	pkgPath *[9]byte
	fields  []field
}

type field struct {
	name   uintptr
	typ    *rtype
	offset uintptr
}

type arrayType struct {
	rtype
	elem, slice *rtype
	n           uintptr
}

type mapType struct {
	rtype
	key, elem, group *rtype
}

type funcType struct {
	rtype
	in, out uint16 // out has the top bit set for ...
}

func (t *rtype) Kind() reflect.Kind { return reflect.Kind(t.kind & 31) }

func (t *rtype) fields() []field { return (*structType)(unsafe.Pointer(t)).fields }

func (t *rtype) elem() *rtype { return (*arrayType)(unsafe.Pointer(t)).elem }

// runtimes reports whether t is a struct type of package runtime. A P has the
// last pointers that were written, for one.
func (t *rtype) runtimes() bool {
	if t.Kind() != reflect.Struct {
		return false
	}
	pkg := (*structType)(unsafe.Pointer(t)).pkgPath // an internal/abi.Name
	const name = "runtime"
	return pkg != nil && pkg[1] == uint8(len(name)) && string(pkg[2:2+len(name)]) == name
}

// closure reports whether the compiler made the type for closures: a struct that
// begins with F uintptr, the code.
func (t *rtype) closure() bool {
	if t.Kind() != reflect.Struct || len(t.fields()) == 0 {
		return false
	}
	f := t.fields()[0]
	name := *(**[3]byte)(unsafe.Pointer(&f.name)) // an internal/abi.Name
	return f.typ.Kind() == reflect.Uintptr && name[1] == 1 && name[2] == 'F'
}

func at(p uintptr) *rtype { return *(**rtype)(unsafe.Pointer(&p)) }

func word(p uintptr) uintptr { return **(**uintptr)(unsafe.Pointer(&p)) }

// NewSearch prepares a search for values of types, if values is set, and for
// what is known about the types in about. data are the parts of the program's
// memory outside the heap to look at too. Values with one of the types own, a
// pointer to one or a map of that type in them don't count, and neither do
// those that have an interface with one of beside.
//
// More may be added to about later, with Add.
func NewSearch(types, about []Type, values bool, data [][2]uintptr, own, beside []Type) *Search {
	s := &Search{values: values, types: slices.Clone(types), data: data, beside: slices.Clone(beside), own: []Type{TypeOf(reflect.TypeFor[Type]())}}
	s.Add(slices.Concat(types, about)...)
	c := make(chan [3]*byte, 1)
	s.hchan = typeAt(uintptr(*(*unsafe.Pointer)(unsafe.Pointer(&c))))
	head := *(**[12]Type)(unsafe.Pointer(&c)) // hchan is not smaller
	s.elemType = uintptr(max(0, slices.Index(head[:], TypeOf(reflect.TypeFor[[3]*byte]())))) * 8
	for _, p := range own {
		if t := at(uintptr(p)); t.Kind() == reflect.Map { // its values are in groups
			p = Type(unsafe.Pointer((*mapType)(unsafe.Pointer(t)).group))
		}
		s.own = append(s.own, p)
	}
	return s
}

// Add adds types that the search is about.
func (s *Search) Add(about ...Type) {
	s.about = append(s.about, about...)
	slices.Sort(s.about)
	s.about = slices.Compact(s.about)
	if n := len(s.about); n > 0 {
		s.lo, s.hi = s.about[0], s.about[n-1]
	}
}

// TypeOf returns the address of the descriptor of t.
func TypeOf(t reflect.Type) Type { return (*[2]Type)(unsafe.Pointer(&t))[1] }

func (s *Search) isAbout(p uintptr) bool {
	return Type(p) >= s.lo && Type(p) <= s.hi && contains(s.about, Type(p))
}

// Has reports whether a value of the type at p has one of the changed types in
// it, not only a pointer to one.
func (s *Search) Has(t Type) bool { return s.look(at(uintptr(t))).value }

// Kind returns the kind of the type at p.
func (s *Search) Kind(p Type) reflect.Kind { return at(uintptr(p)).Kind() }

// Concerns reports whether the type at p is made of one of the changed types in
// a way that code which knows about it may know about the fields.
func (s *Search) Concerns(p Type) bool {
	t := at(uintptr(p))
	switch t.Kind() {
	case reflect.Pointer, reflect.Slice, reflect.Chan:
		return s.look(t.elem()).value
	case reflect.Map:
		m := (*mapType)(unsafe.Pointer(t))
		return s.look(m.key).value || s.look(m.elem).value
	case reflect.Func:
		f := (*funcType)(unsafe.Pointer(t))
		from := unsafe.Sizeof(funcType{})
		if t.tflag&1 != 0 { // an uncommonType comes first
			from += 16
		}
		for _, t := range unsafe.Slice((**rtype)(unsafe.Add(unsafe.Pointer(t), from)), int(f.in)+int(f.out&(1<<15-1))) {
			if s.look(t).value {
				return true
			}
		}
		return false
	}
	return s.look(t).value
}

func (s *Search) look(t *rtype) known {
	p := Type(unsafe.Pointer(t))
	slot := &s.seen[(p>>5^p>>19)%Type(len(s.seen))]
	if slot.typ == p {
		return *slot
	}
	k := known{typ: p, value: contains(s.types, p), own: contains(s.own, p)}
	add := func(t *rtype) {
		in := s.look(t)
		k.value, k.own = k.value || in.value, k.own || in.own
	}
	switch t.Kind() {
	case reflect.Array:
		add(t.elem())
	case reflect.Struct:
		for _, f := range t.fields() {
			add(f.typ)
		}
	case reflect.Pointer:
		k.own = k.own || contains(s.own, Type(unsafe.Pointer(t.elem())))
	}
	*slot = k
	return k
}

func contains(list []Type, p Type) bool {
	for _, x := range list {
		if x == p {
			return true
		}
	}
	return false
}

//go:linkname forEachGRace runtime.forEachGRace
func forEachGRace(fn func(gp unsafe.Pointer))

//go:linkname spanOfHeap runtime.spanOfHeap
func spanOfHeap(p uintptr) *mspan

//go:linkname isFree runtime.(*mspan).isFree
func isFree(s *mspan, index uintptr) bool

//go:linkname objBase runtime.(*mspan).objBase
func objBase(s *mspan, addr uintptr) uintptr

// heapBits returns the bitmap of the block at addr, which has up to 512 bytes: a
// bit for each word, which is set if the garbage collector takes the word for a
// pointer.
//
//go:linkname heapBits runtime.(*mspan).heapBitsSmallForAddr
func heapBits(s *mspan, addr uintptr) uintptr

//go:linkname gcphase runtime.gcphase
var gcphase uint32

// mspan is the beginning of a runtime.mspan. Start and TestSpan check it.
type mspan struct {
	_         [3]uintptr
	start     uintptr
	pages     uintptr
	_         uintptr
	freeIndex uint16
	count     uint16
	_         [46]byte
	class     uint8 // the lowest bit is set if the values have no pointers
	state     uint8
	_         [4]byte
	size      uintptr // of each value, with what the runtime puts in front
}

const pageSize = 8192

// Gone reports whether nothing is left. The world has to be stopped.
func (s *Search) Gone() bool {
	s.Type, s.Count, s.About, s.In, s.Closure, s.Busy = 0, 0, false, 0, 0, gcphase != 0
	if s.Busy {
		return false
	}
	current = s
	forEachGRace(lookAt)
	current = nil
	if s.Busy {
		return false
	}
	for _, d := range s.data {
		for p := d[0]; p+8 <= d[1]; p += 8 {
			if s.isAbout(word(p)) {
				s.found(Type(word(p)), true, 0, p)
			}
		}
	}
	eachSpan(s.span)
	return s.Count == 0 && s.Closure == 0
}

func (s *Search) span(span *mspan) {
	size := span.size
	for i := range uintptr(span.count) {
		if isFree(span, i) {
			continue
		}
		p := span.start + i*size
		t := typeAt(p)
		if t == unknown && span.class&1 != 0 || s.skips(p) {
			continue // a tiny one, see noted
		}
		if t == unknown && size > 512 && size <= 32<<10 {
			t = word(p) // from before Start
		}
		if t != untyped && len(s.Closures) > 0 && (t == unknown || at(t).closure()) {
			q := p
			if headed(p, size) {
				q += 8
			}
			// The code is what a closure begins with.
			if w := word(q); w >= s.Closures[0] && w <= s.Closures[len(s.Closures)-1] {
				if _, ok := slices.BinarySearch(s.Closures, w); ok {
					s.Closure = w
				}
			}
		}
		if t == untyped {
			// Bytes, or the hash of something. Or a channel whose buffer has no
			// pointers, or that has none.
			if size > s.elemType {
				// The buffer is part of the block then. Bytes that were not
				// cleared can have anything in them.
				if w := word(p + s.elemType); s.isAbout(w) && word(p+16)-p < size && word(p+24)&0xffff == at(w).size {
					s.channel(p)
				}
			}
			continue
		}
		if t == s.hchan && t != unknown {
			s.channel(p)
			continue
		}
		var typ *rtype
		if t != unknown {
			typ = at(t)
			k := s.look(typ)
			if k.own || typ.runtimes() {
				continue
			}
			if k.value && s.values {
				s.found(Type(t), false, 0, p)
				continue
			}
			if typ.ptrBytes == 0 && typ.Kind() != reflect.Uintptr && typ.Kind() != reflect.Struct {
				continue
			}
		}
		end := p + size
		if typ != nil && typ.size > 0 {
			// The runtime rounds the size up, and doesn't clear what that adds:
			// it can have the address of a type from an earlier value.
			at := p
			if headed(p, size) {
				at += 8
			}
			end = at + (end-at)/typ.size*typ.size
		}
		for q := p; q+8 <= end; q += 8 {
			if w := word(q); s.isAbout(w) && !s.isBeside(p, size) {
				if in := s.boxed(typ, p, q, size); in && s.nameless(w) {
					s.found(Type(w), false, 0, q)
				} else if !in {
					s.found(Type(w), true, Type(unsafe.Pointer(typ)), q)
				}
			}
		}
	}
}

// channel is for a channel at p, if there is one: what it can hold has the size
// of the old type also when it is empty.
func (s *Search) channel(p uintptr) {
	if w := word(p + s.elemType); s.values && s.isAbout(w) && s.look(at(w)).value {
		s.found(Type(w), false, Type(s.hchan), p)
	}
}

// nameless reports whether the type at p has a changed one in it, and is
// nothing but a string or a slice. The runtime puts such a value on the heap as
// one of those when it goes into an interface, which alone has the type then.
func (s *Search) nameless(p uintptr) bool {
	t := at(p)
	if !s.values || !s.look(t).value {
		return false
	}
	for {
		switch t.Kind() {
		case reflect.String, reflect.Slice:
			return true
		case reflect.Struct:
			if len(t.fields()) != 1 {
				return false
			}
			t = t.fields()[0].typ
		case reflect.Array:
			if (*arrayType)(unsafe.Pointer(t)).n != 1 {
				return false
			}
			t = t.elem()
		default:
			return false
		}
	}
}

func (s *Search) skips(p uintptr) bool {
	for _, r := range s.Skip {
		if r[0]-8 <= p && p < r[1] { // see noted
			return true
		}
	}
	return false
}

func (s *Search) isBeside(p, size uintptr) bool {
	if size > 256 {
		return false
	}
	for q := p; q+8 <= p+size; q += 8 {
		if contains(s.beside, Type(word(q))) {
			return true
		}
	}
	return false
}

func (s *Search) found(t Type, about bool, in Type, at uintptr) {
	switch {
	case s.Count > 0 && about && !s.About:
		return // values say more
	case s.Count == 0 || s.About && !about:
		s.Type, s.About, s.In, s.At, s.Count = t, about, in, at, 0
	}
	s.Count++
}

// boxed reports whether the type at q only says what is in an interface there,
// in the value of type t at p. What is in it is found by itself, unless it is
// in the interface instead of a pointer to it.
func (s *Search) boxed(t *rtype, p, q, size uintptr) bool {
	if t == nil || t.size == 0 || at(word(q)).direct() && at(word(q)).Kind() != reflect.Pointer && s.values {
		return false
	}
	if headed(p, size) {
		p += 8
	}
	if q < p {
		return true // the runtime's own
	}
	off := (q - p) % t.size
	for {
		switch t.Kind() {
		case reflect.Interface:
			// Nothing is found in a nil pointer: it is there for its type, as the
			// key of a map for example.
			return off == 0 && (at(word(q)).Kind() != reflect.Pointer || word(q+8) != 0)
		case reflect.Array:
			t = t.elem()
			off %= t.size
		case reflect.Struct:
			var in *rtype
			for _, f := range t.fields() {
				if f.offset <= off && off < f.offset+f.typ.size {
					in, off = f.typ, off-f.offset
					break
				}
			}
			if in == nil {
				return false
			}
			t = in
		default:
			return false
		}
	}
}

// headed reports whether the runtime puts the type in front of the value in the
// block at p, see noted.
func headed(p, size uintptr) bool {
	return size > 512 && p%pageSize != 0 || size > 512 && size < 32<<10
}

// direct reports whether an interface has a value of the type itself, which is
// a pointer then. The flag moved in Go 1.26.
func (t *rtype) direct() bool { return (t.kind|t.tflag)&(1<<5) != 0 }

var (
	current *Search
	pcs     [64]uintptr
)

//go:linkname readgstatus runtime.readgstatus
func readgstatus(gp unsafe.Pointer) uint32

//go:linkname gcallers runtime.gcallers
func gcallers(gp unsafe.Pointer, skip int, pcbuf []uintptr) int

//go:linkname findfunc runtime.findfunc
func findfunc(pc uintptr) funcInfo

//go:linkname funcname runtime.funcname
func funcname(f funcInfo) string

type funcInfo struct{ fn, datap unsafe.Pointer }

const (
	gIdle      = 0
	gRunnable  = 1
	gWaiting   = 4
	gDead      = 6
	gDeadExtra = 11
	gScan      = 0x1000
	schedSP    = 56 // see internal/trampoline
)

// lookAt sets Busy if a goroutine may be about to use the old fields without
// any function on its stack that has the type in its source: it is allocating,
// and the type was not noted yet, or it reads or makes a value by its
// descriptor.
var lookAt = func(gp unsafe.Pointer) {
	s := current
	st := readgstatus(gp) &^ gScan
	switch {
	case s.Busy, st == gIdle, st == gDead, st == gDeadExtra:
		return
	}
	var here byte
	bounds := (*[2]uintptr)(gp)
	if sp := uintptr(unsafe.Pointer(&here)); bounds[0] <= sp && sp < bounds[1] {
		return // this one
	}
	sp := *(*uintptr)(unsafe.Add(gp, schedSP)) &^ 7
	if sp < bounds[0] || sp > bounds[1] {
		s.Busy = true // can't tell
		return
	}
	if s.values {
		// An interface with a value of such a type can be in any function.
		for p := sp; p+8 <= bounds[1]; p += 8 {
			if w := word(p); s.isAbout(w) && s.nameless(w) {
				s.found(Type(w), false, 0, p)
			}
		}
	}
	inRuntime, reflects := true, st != gWaiting
	for skip := 0; ; {
		n := gcallers(gp, skip, pcs[:])
		for _, pc := range pcs[:n] {
			f := findfunc(pc - 1)
			if f.fn == nil {
				continue
			}
			name := funcname(f)
			if inRuntime = inRuntime && strings.HasPrefix(name, "runtime."); inRuntime {
				if strings.HasPrefix(name, "runtime.malloc") || strings.HasPrefix(name, "runtime.newobject") {
					s.Busy = true
					return
				}
			}
			reflects = reflects || strings.HasPrefix(name, "reflect.") || strings.HasPrefix(name, "encoding/")
		}
		if n < len(pcs) {
			break
		}
		skip += n
	}
	if !reflects {
		return
	}
	for ; sp+8 <= bounds[1]; sp += 8 {
		if s.isAbout(word(sp)) {
			s.Busy, s.Type = true, Type(word(sp))
			return
		}
	}
}
