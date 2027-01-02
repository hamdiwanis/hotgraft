package heap

import (
	"cmp"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// Holders looks for what still has the old value of a variable, or a part of
// it, when that is about to get another one. It runs while the world is
// stopped, right before that, so it allocates nothing then.
//
// First it follows the pointers from the variables, by their types, and notes
// each block of the heap that it gets to, and each value in the program's image
// that has no name of its own: the compiler puts parts of an initial value
// there. Then it goes through everything else: the variables of the program, the
// stacks of all goroutines and all blocks of the heap. A word that points to what
// was noted is somebody who has it.
//
// Only the first part goes by types. The second takes each word for a pointer
// that the garbage collector takes for one, so it misses nothing. All others
// can have any number, and some look like a pointer to the value: the address
// where a goroutine's stack ends is that of the next block, and the end of a
// block that a value doesn't fill has what was there before.
//
// Strings don't count, nor what they point to: nobody can change one, and code
// has a copy of a number likewise. What another variable of the program has
// besides the value is found like the rest.
//
// Two things in a value are never on the heap, and the same for everybody: a
// function that has captured nothing, and the address of a variable. Others can
// have these without having them from the value. But if the program got to have
// one after main began, it may be from there, so that counts as well, unless the
// new value has the same one at the same place.
//
// On the way, each part of the value is compared with what it was when main
// began (Snapshot). If the program has changed it, a fresh start would do that
// again, to the new value.
//
// The new values are in copies of the variables until then. What points to one
// of these would not point to the variable, so that is found too.
type Holders struct {
	roots  []Root
	image  Image
	skip   [][2]uintptr // parts of it that don't count
	copies [][2]uintptr
	own    []uintptr // blocks that only have addresses, see Own
	leave  []uintptr // blocks that don't belong to the value, see Leave
	adds   *Snapshot // if it is set, what is found is noted there, and nothing else done
	*tables
}

// Image is the memory of the program that is not on the heap, and that of loaded
// modules.
type Image struct {
	Pointers  [][3]uintptr // the parts with variables that have pointers, each with the address of a bitmap that tells which words are some
	Variables [][2]uintptr // the parts with all variables
	Named     []uintptr    // the addresses of all variables
	Numbers   [2]uintptr   // runtime.staticuint64s, where interfaces point to that have a small number
	// Start is what was there when main began. Without it the value counts as
	// unchanged, and everybody who has something of it has that from there.
	Start *Snapshot
	// Lazy are pointers to types whose values change when they are used. Whether the program
	// has changed one otherwise, hgo finds out from the source.
	Lazy []Type
	// Flat are types that are like a number, although there is a pointer in it.
	Flat []Type
}

// Root is a variable.
type Root struct {
	Addr, Size uintptr
	Type       Type // 0 if it is not known
	// Stays is set for a variable that only has to be as it was: nothing is
	// written to it, or the value that it points to stays the same one.
	Stays bool
	// New is where the new value is, 0 if there is none.
	New uintptr
}

// tables is what Gone needs. It doesn't look at it, nor at blocks without
// pointers such as those of its slices.
type tables struct {
	blocks  []uintptr // a hash table of the blocks
	walks   []walk    // the same of what was followed
	queue   []walk
	next    int // in queue
	nblocks int
	nparts  int
	ncodes  int
	nshared int
	lo, hi  uintptr // of what was noted
	filter  [1 << 13]uint64
	parts   [1 << 10][2]uintptr // of the value, in the image
	codes   [1 << 8]uintptr     // of functions in the value
	shared  [1 << 11]shared     // what is not on the heap and others can have too: functions and addresses of variables
	news    [1 << 13][2]uintptr // a hash table of these in the new values, each with its path
	nnews   int
	several bool // there is more than one way to a part of the value
	path    uintptr
	lazy    bool    // for what is followed now, see Image.Lazy
	stays   bool    // the same for Root.Stays
	same    uintptr // the block that before was asked about last, and had not changed
	pcs     [64]uintptr
	g       [2]uintptr // a block, for isG
	isG     bool
	isNew   bool // what is followed now is a new value
	stack   stack
	Found   Holder
	Copied  bool // that is not about the value, but points to a copy
	Changed bool // the program has changed the value, or one of those that stay
	Root    int  // the one that is about
	Full    bool // the tables were too small
	Unclear bool // the value has a pointer that says nothing about what is there
	Busy    bool // it can't be told now
}

// Holder is who has something of the value. The zero value is nobody.
type Holder struct {
	Where
	At   uintptr // the address of the pointer, unless it is a goroutine
	To   uintptr // the pointer
	Type Type    // of the block that is in, 0 if it is not known
	PCs  [32]uintptr
}

// Where is the kind of a Holder.
type Where uint8

const (
	Nobody Where = iota
	Variable
	Goroutine
	Block
)

type walk struct {
	at, typ, n uintptr
	path       uintptr // how one gets there from the variable: a checksum of field offsets and indexes
	lazy       bool
}

type shared struct {
	p    uintptr
	same bool // the new value has it there too
	fn   bool // it is a function
}

// Plain reports whether a value of the type at t has no pointers but those in
// strings. There is no need to look for who has it then.
func Plain(t Type) bool {
	if t == 0 {
		return false
	}
	return plain(at(uintptr(t)))
}

func plain(t *rtype) bool {
	if t.ptrBytes == 0 {
		return true
	}
	switch t.Kind() {
	case reflect.String:
		return true
	case reflect.Array:
		return plain(t.elem())
	case reflect.Struct:
		return !slices.ContainsFunc(t.fields(), func(f field) bool { return !plain(f.typ) })
	}
	return false
}

// NewHolders prepares to look for who has the values of roots. What is in the
// parts skip of the image doesn't count. copies is where the new values are.
func NewHolders(roots []Root, image Image, skip, copies [][2]uintptr) (*Holders, error) {
	if !spansKnown() {
		return nil, errVersion
	}
	image.Pointers, image.Variables, image.Named = slices.Clone(image.Pointers), slices.Clone(image.Variables), slices.Clone(image.Named)
	slices.SortFunc(image.Variables, func(a, b [2]uintptr) int { return cmp.Compare(a[0], b[0]) })
	slices.Sort(image.Named)
	h := &Holders{roots: roots, image: image, skip: slices.Clone(skip), copies: slices.Clone(copies)}
	h.grow(1 << 12)
	return h, nil
}

// Own leaves out a map of the agent, which has the addresses of variables. It
// may not change until Gone.
func (h *Holders) Own(m map[string]uintptr) {
	p := *(*uintptr)(unsafe.Pointer(&m))
	if p == 0 {
		return
	}
	groups := func(p uintptr) {
		if s := spanOfHeap(p); s != nil {
			h.own = append(h.own, objBase(s, p))
		}
	}
	// As in table.
	dir, n := word(p+16), word(p+24)
	if n == 0 {
		groups(dir)
	}
	for i := range n {
		groups(word(word(dir+i*8) + 16))
	}
	runtime.KeepAlive(m)
}

// OwnBlock leaves out the block at p, which is the agent's.
func (h *Holders) OwnBlock(p unsafe.Pointer) {
	if s := spanOfHeap(uintptr(p)); s != nil {
		h.own = append(h.own, objBase(s, uintptr(p)))
	}
}

// Leave tells that the block at p doesn't belong to the value, which only has a
// pointer to it.
func (h *Holders) Leave(p uintptr) { h.leave = append(h.leave, p) }

// grow makes room for n blocks.
func (h *Holders) grow(n int) {
	h.tables = &tables{blocks: make([]uintptr, 2*n), walks: make([]walk, 2*n), queue: make([]walk, 0, n)}
}

// The most blocks that a value may have.
const maxBlocks = 1 << 20

// Grow makes more room, if that is why Gone failed and it is not too much.
func (h *Holders) Grow() bool {
	n := cap(h.queue)
	if !h.Full || n >= maxBlocks {
		return false
	}
	*h.tables = tables{}
	h.grow(n * 8)
	return true
}

// Gone reports whether nobody else has something of the values. The world has to
// be stopped.
func (h *Holders) Gone() bool {
	holders = h
	ok := h.gone()
	holders = nil
	return ok
}

func (h *Holders) gone() bool {
	h.Found, h.Copied, h.Full, h.Unclear, h.Busy = Holder{}, false, false, false, gcphase != 0
	if h.Busy {
		return false
	}
	h.nnews = 0
	clear(h.news[:])
	h.reset()
	h.isNew = true
	for i, r := range h.roots {
		if r.New != 0 && r.Type != 0 {
			h.path = mix(0, uintptr(i))
			h.value(r.New, at(uintptr(r.Type)))
		}
	}
	h.follow()
	h.isNew = false
	for _, stays := range []bool{true, false} {
		h.reset()
		h.stays = stays
		for i, r := range h.roots {
			if r.Stays != stays {
				continue
			}
			h.Root, h.path = i, mix(0, uintptr(i))
			h.intact(r.Addr, r.Size)
			if r.Type != 0 {
				h.value(r.Addr, at(uintptr(r.Type)))
			} else {
				h.words(r.Addr, r.Size)
			}
			if h.follow(); h.Full || h.Unclear || h.Changed {
				return false
			}
		}
	}
	if h.settle(); h.Full {
		return false
	}
	if h.nblocks == 0 && h.nparts == 0 && h.nshared == 0 && len(h.copies) == 0 {
		return true
	}
	for _, c := range h.copies {
		h.note(c[0], c[1]-c[0])
	}
	forEachGRace(heldByG)
	if h.Busy || h.Found.Where != Nobody {
		return false
	}
	for _, d := range h.image.Pointers {
		for p := d[0]; p+8 <= d[1]; p += 8 {
			w := word(p)
			if !h.maybe(w) || !marked(d[2], (p-d[0])/8) {
				continue
			}
			if h.Copied = in(h.copies, w); h.Copied || h.hit(w) && !h.inRoot(p) && !h.inImage(p) && !in(h.skip, p) && !h.before(p, 0) {
				h.Found = Holder{Where: Variable, At: p, To: w}
				return false
			}
		}
	}
	for _, s := range spans() {
		if s.state == spanInUse && s.class&1 == 0 && !h.span(s) {
			return false
		}
	}
	return true
}

// reset forgets what was noted.
func (h *Holders) reset() {
	clear(h.blocks)
	clear(h.walks)
	clear(h.filter[:])
	h.queue, h.next, h.nblocks, h.nparts, h.ncodes, h.nshared, h.lo, h.hi = h.queue[:0], 0, 0, 0, 0, 0, ^uintptr(0), 0
	h.several, h.lazy, h.stays, h.same, h.Full, h.Unclear, h.Changed = false, false, false, 0, false, false, false
}

// follow goes through the queue.
func (h *Holders) follow() {
	for ; h.next < len(h.queue) && !h.Full && !h.Unclear && !h.Changed; h.next++ {
		w := h.queue[h.next]
		h.lazy, h.path = w.lazy, w.path
		if w.typ == 0 {
			h.words(w.at, w.n)
			continue
		}
		t := at(w.typ)
		for n := range w.n {
			h.path = mix(w.path, n)
			h.value(w.at+n*t.size, t)
		}
	}
	h.lazy = false
}

// intact sees to it that the size bytes at p, which belong to a value, are as
// they were.
func (h *Holders) intact(p, size uintptr) {
	if h.isNew {
		return
	}
	if h.adds != nil {
		if s := spanOfHeap(p); s != nil {
			h.adds.put(s, objBase(s, p))
		}
		return
	}
	h.Changed = h.Changed || !h.lazy && h.image.Start != nil && !h.image.Start.Has(p, size)
}

// before reports whether the word at p has had its value since main began: then
// it is not from the value. b is the block that it is in, 0 if it is a variable.
func (h *Holders) before(p, b uintptr) bool {
	if h.image.Start == nil {
		return false
	}
	if b == 0 {
		return h.image.Start.Has(p, 8)
	}
	if h.same != b && h.image.Start.Has(b, 1) {
		h.same = b
	}
	return h.same == b
}

// share notes something in the value that is not on the heap. fn is whether it is a
// function.
func (h *Holders) share(p uintptr, fn bool) {
	if h.lazy || h.adds != nil || h.stays {
		return // what is in a template, say, is from the library
	}
	i := (p ^ h.path) * hashBy >> 20 % uintptr(len(h.news))
	for h.news[i][0] != 0 && h.news[i] != [2]uintptr{p, h.path} {
		i = (i + 1) % uintptr(len(h.news))
	}
	if h.isNew {
		if h.news[i][0] == 0 && h.nnews < len(h.news)/2 { // without some of them, more counts
			h.news[i] = [2]uintptr{p, h.path}
			h.nnews++
		}
		return
	}
	if h.nshared == len(h.shared) {
		h.Unclear = true
		return
	}
	h.shared[h.nshared] = shared{p, h.news[i][0] != 0, fn}
	h.nshared++
}

// settle leaves out of what is shared what the new value has too: whoever got it
// from there has the right one. Of a part with several ways to it only one is
// known.
func (h *Holders) settle() {
	n := 0
	for _, s := range h.shared[:h.nshared] {
		if s.same && !h.several || slices.ContainsFunc(h.shared[:n], func(o shared) bool { return o.p == s.p }) {
			continue
		}
		h.shared[n] = s
		n++
		h.note(s.p, 8)
		if s.fn {
			h.code(s.p)
		}
	}
	h.nshared = n
}

// mix adds a step to a path.
func mix(path, step uintptr) uintptr {
	path = (path ^ step) * hashBy
	return path ^ path>>29
}

// span reports whether nothing in the span has something of the values.
func (h *Holders) span(s *mspan) bool {
	end := s.start + uintptr(s.count)*s.size
	for p := s.start; p+8 <= end; p += 8 {
		w := word(p)
		if !h.maybe(w) {
			continue
		}
		copied := in(h.copies, w)
		if !copied && !h.hit(w) {
			continue
		}
		i := (p - s.start) / s.size
		b := s.start + i*s.size
		if s.size <= 512 && heapBits(s, b)>>((p-b)/8)&1 == 0 {
			continue
		}
		if isFree(s, i) || !copied && h.has(b) || p-uintptr(unsafe.Pointer(h.tables)) < unsafe.Sizeof(tables{}) {
			continue
		}
		if h.g, h.isG = [2]uintptr{b, b + s.size}, false; s.size < 2048 {
			forEachGRace(isG)
		}
		if h.isG {
			continue // its turn was before, and if it is over there can be anything
		}
		t := blockType(s, b)
		if t != 0 && s.size > 512 && at(t).runtimes() {
			// A P, which has the last pointers that were written, or an M. What a
			// goroutine or a timer of the runtime has is in smaller ones.
			continue
		}
		if slices.Contains(h.own, b) || t != 0 && !pointerAt(at(t), b, p, s.size) || !copied && h.before(p, b) {
			continue
		}
		h.Found, h.Copied = Holder{Where: Block, At: p, To: w, Type: Type(t)}, copied
		return false
	}
	return true
}

// marked reports whether bit i of a bitmap is set.
func marked(bits, i uintptr) bool {
	p := bits + i/8
	return **(**byte)(unsafe.Pointer(&p))>>(i%8)&1 != 0
}

// pointerAt reports whether there can be a pointer at p, in the block at b of
// values of type t.
func pointerAt(t *rtype, b, p, size uintptr) bool {
	end := b + size
	if headed(b, size) {
		b += 8
	}
	if t.size == 0 || p < b {
		return p >= b
	}
	if n := (end - b) / t.size; n > 0 && p-b >= n*t.size {
		return false // no value has room there
	}
	for off := (p - b) % t.size; ; {
		switch t.Kind() {
		case reflect.Array:
			t = t.elem()
			off %= t.size
		case reflect.Struct:
			i := 0
			for fs := t.fields(); i < len(fs) && (off < fs[i].offset || off >= fs[i].offset+fs[i].typ.size); {
				i++
			}
			if i == len(t.fields()) {
				return false // between two
			}
			t, off = t.fields()[i].typ, off-t.fields()[i].offset
		default:
			return t.ptrBytes > off
		}
	}
}

// value notes what the value of type t at p points to.
func (h *Holders) value(p uintptr, t *rtype) {
	if t.ptrBytes == 0 || h.Full || h.Unclear || h.Changed || slices.Contains(h.image.Flat, Type(unsafe.Pointer(t))) {
		return
	}
	w := word(p)
	switch t.Kind() {
	case reflect.Pointer:
		e, was := t.elem(), h.lazy
		h.lazy = was || slices.Contains(h.image.Lazy, Type(unsafe.Pointer(t)))
		if !isType(e) && w != 0 {
			if spanOfHeap(w) == nil && h.isNamed(w) && !h.inRoot(w) {
				h.share(w, false)
			} else {
				h.target(w, e, 1)
			}
		}
		h.lazy = was
	case reflect.Slice:
		h.target(w, t.elem(), word(p+16))
	case reflect.Map:
		h.table(w, (*mapType)(unsafe.Pointer(t)))
	case reflect.Func:
		h.closure(w)
	case reflect.Interface:
		if w == 0 {
			return
		}
		if len((*interfaceType)(unsafe.Pointer(t)).methods) > 0 {
			w = word(w + 8) // from the table of methods, an internal/abi.ITab
		}
		if in := at(w); in.direct() {
			h.value(p+8, in)
		} else {
			h.target(word(p+8), in, 1)
		}
	case reflect.Chan, reflect.UnsafePointer:
		h.loose(w)
	case reflect.Array:
		e := t.elem()
		path := h.path
		for i := range (*arrayType)(unsafe.Pointer(t)).n {
			h.path = mix(path, i)
			h.value(p+i*e.size, e)
		}
		h.path = path
	case reflect.Struct:
		path := h.path
		for _, f := range t.fields() {
			h.path = mix(path, f.offset)
			h.value(p+f.offset, f.typ)
		}
		h.path = path
	}
}

// isType reports whether t is the type of types.
func isType(t *rtype) bool { return t == at(types[0]) || t == at(types[1]) }

var types = func() [2]uintptr { // reflect.rtype, and internal/abi.Type in it
	t := at(uintptr(TypeOf(reflect.TypeOf(reflect.TypeOf(0))))).elem()
	return [2]uintptr{uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(t.fields()[0].typ))}
}()

type interfaceType struct {
	rtype
	pkgPath uintptr
	methods []uint64
}

// target notes that there are n values of type t at p.
func (h *Holders) target(p uintptr, t *rtype, n uintptr) {
	size := t.size * n
	if p == 0 || size == 0 || slices.Contains(h.leave, p) {
		return
	}
	s := spanOfHeap(p)
	if s == nil {
		if h.isNew && !h.isNamed(p) {
			h.push(walk{p, uintptr(unsafe.Pointer(t)), n, h.path, h.lazy}) // in a module that is not in the image yet
			return
		}
		if !h.inData(p) || h.isNamed(p) || h.inRoot(p) || h.inImage(p) {
			return // constant, or a variable of its own
		}
		if h.nparts == len(h.parts) {
			h.Unclear = true
			return
		}
		h.intact(p, size)
		h.parts[h.nparts] = [2]uintptr{p, p + size}
		h.nparts++
		h.note(p, size)
	} else {
		h.intact(p, size)
		if s.class == tinyClass {
			for i := range min(size, 16) {
				h.block(p + i)
			}
			h.note(p, size)
			return
		}
		b := objBase(s, p)
		h.block(b)
		h.note(b, s.size)
		n = min(n, (b+s.size-p)/t.size)
	}
	if t.ptrBytes != 0 {
		h.push(walk{p, uintptr(unsafe.Pointer(t)), n, h.path, h.lazy})
	}
}

// table notes a map, an internal/runtime/maps.Map, of type t.
func (h *Holders) table(m uintptr, t *mapType) {
	if m == 0 || !h.raw(m) {
		return
	}
	dir, n := word(m+16), word(m+24)
	if n == 0 {
		h.groups(dir, t, 1)
		return
	}
	if !h.raw(dir) {
		return
	}
	for i := range n {
		if g := word(dir + i*8); h.raw(g) {
			h.groups(word(g+16), t, word(g+24)+1)
		}
	}
}

// groups notes n groups of a map at p. The same entry can be elsewhere in another
// map, so no path in there is the same one in the new value.
func (h *Holders) groups(p uintptr, t *mapType, n uintptr) {
	path := h.path
	if h.path = mix(path, 1); h.isNew {
		h.path = mix(path, 2)
	}
	h.target(p, t.group, n)
	h.path = path
}

// raw notes the block that p points to, and reports whether there is one.
func (h *Holders) raw(p uintptr) bool {
	s := spanOfHeap(p)
	if s == nil {
		h.Unclear = h.Unclear || h.adds == nil && p != 0 && h.inData(p)
		return false
	}
	b := objBase(s, p)
	h.intact(b, 8)
	h.block(b)
	h.note(b, s.size)
	return true
}

// closure notes the value of a function.
func (h *Holders) closure(p uintptr) {
	if p == 0 {
		return
	}
	if spanOfHeap(p) == nil {
		h.share(p, true) // it has captured nothing
		return
	}
	h.loose(p)
	h.code(p)
}

// code notes the code of the function at p.
func (h *Holders) code(p uintptr) {
	if h.ncodes == len(h.codes) {
		h.Full = true
		return
	}
	code := word(p)
	if !slices.Contains(h.codes[:h.ncodes], code) {
		h.codes[h.ncodes] = code
		h.ncodes++
	}
}

// loose notes what p points to, if it is a pointer. Its type is not known.
func (h *Holders) loose(p uintptr) {
	s := spanOfHeap(p)
	if s == nil {
		if h.adds == nil && h.inData(p) && !h.isNamed(p) && !h.inRoot(p) && !h.inImage(p) {
			h.Unclear = true
		}
		return
	}
	if s.class == tinyClass {
		h.intact(p, 16-p%16) // there is no telling how long it is
		for q := p; q < p&^15+16; q++ {
			h.block(q)
		}
		h.note(p, 1)
		return
	}
	b := objBase(s, p)
	h.intact(b, s.size)
	h.block(b)
	h.note(b, s.size)
	if s.class&1 != 0 {
		return
	}
	at, n := b, s.size
	if headed(b, s.size) {
		at, n = b+8, n-8
	}
	if t := blockType(s, b); t != 0 && word(t) > 0 {
		h.push(walk{at, t, n / word(t), mix(h.path, p-b), h.lazy})
	} else {
		h.push(walk{at, 0, n, mix(h.path, p-b), h.lazy})
	}
}

// words notes what the words of a variable or a block point to.
func (h *Holders) words(p, n uintptr) {
	bits := ^uintptr(0)
	if s := spanOfHeap(p); s != nil && s.size <= 512 {
		bits = heapBits(s, p)
	}
	path := h.path
	for i := range n / 8 {
		if i >= 64 || bits>>i&1 != 0 {
			h.path = mix(path, i)
			h.loose(word(p + i*8))
		}
	}
}

// push adds to what is to be followed, unless that was there already.
func (h *Holders) push(w walk) {
	i := (w.at ^ w.typ>>3) * hashBy >> 20 % uintptr(len(h.walks))
	for ; h.walks[i].at != 0; i = (i + 1) % uintptr(len(h.walks)) {
		if o := h.walks[i]; o.at == w.at && o.typ == w.typ && o.n == w.n && o.lazy == w.lazy {
			h.several = h.several || o.path != w.path
			return
		}
	}
	if len(h.queue) == cap(h.queue) {
		h.Full = true
		return
	}
	h.walks[i] = w
	h.queue = append(h.queue, w)
}

const hashBy = 0x9e3779b97f4a7c15

// block adds a block, or a byte in one that several values share.
func (h *Holders) block(p uintptr) {
	i := p * hashBy >> 20 % uintptr(len(h.blocks))
	for ; h.blocks[i] != 0; i = (i + 1) % uintptr(len(h.blocks)) {
		if h.blocks[i] == p {
			return
		}
	}
	if h.nblocks == len(h.blocks)/2 {
		h.Full = true
		return
	}
	h.blocks[i] = p
	h.nblocks++
}

func (h *Holders) has(p uintptr) bool {
	i := p * hashBy >> 20 % uintptr(len(h.blocks))
	for ; h.blocks[i] != 0; i = (i + 1) % uintptr(len(h.blocks)) {
		if h.blocks[i] == p {
			return true
		}
	}
	return false
}

// note marks the pages of a piece of memory for maybe.
func (h *Holders) note(p, size uintptr) {
	h.lo, h.hi = min(h.lo, p), max(h.hi, p+size)
	for q := p / pageSize; q <= (p+size-1)/pageSize; q++ {
		i := q % uintptr(len(h.filter)*64)
		h.filter[i/64] |= 1 << (i % 64)
	}
}

// maybe reports whether hit can be true. Most of the time it is not.
func (h *Holders) maybe(p uintptr) bool {
	if p-h.lo >= h.hi-h.lo {
		return false
	}
	i := p / pageSize % uintptr(len(h.filter)*64)
	return h.filter[i/64]&(1<<(i%64)) != 0
}

// hit reports whether p points to something that was noted.
func (h *Holders) hit(p uintptr) bool {
	s := spanOfHeap(p)
	switch {
	case s == nil:
		return h.inImage(p) || slices.ContainsFunc(h.shared[:h.nshared], func(s shared) bool { return s.p == p })
	case s.class == tinyClass:
		return h.has(p)
	}
	return h.has(objBase(s, p))
}

func (h *Holders) inImage(p uintptr) bool {
	for i := range h.nparts {
		if h.parts[i][0] <= p && p < h.parts[i][1] {
			return true
		}
	}
	return false
}

// in reports whether p is in one of the parts of memory.
func in(parts [][2]uintptr, p uintptr) bool {
	for _, s := range parts {
		if s[0] <= p && p < s[1] {
			return true
		}
	}
	return false
}

func (h *Holders) inRoot(p uintptr) bool {
	for i := range h.roots {
		if r := &h.roots[i]; !r.Stays && r.Addr <= p && p < r.Addr+r.Size {
			return true
		}
	}
	return false
}

// inData reports whether p is in a variable that can change.
func (h *Holders) inData(p uintptr) bool {
	i, j := 0, len(h.image.Variables)
	for i < j {
		if m := (i + j) / 2; h.image.Variables[m][1] <= p {
			i = m + 1
		} else {
			j = m
		}
	}
	n := h.image.Numbers
	return i < len(h.image.Variables) && h.image.Variables[i][0] <= p && (p < n[0] || p >= n[1])
}

func (h *Holders) isNamed(p uintptr) bool {
	_, ok := slices.BinarySearch(h.image.Named, p)
	return ok
}

// blockType returns the address of the type of the block at b in s, 0 if it is
// not known.
func blockType(s *mspan, b uintptr) uintptr {
	if s.size > 512 && s.size <= 32<<10 {
		return word(b)
	}
	if !On() {
		return 0
	}
	if t := typeAt(b); t != untyped {
		return t
	}
	return 0
}

var holders *Holders // that Gone is at

// isG finds out whether a block is a runtime.g.
var isG = func(gp unsafe.Pointer) {
	h := holders
	h.isG = h.isG || h.g[0] <= uintptr(gp) && uintptr(gp) < h.g[1]
}

// heldByG looks at the stack of a goroutine.
var heldByG = func(gp unsafe.Pointer) {
	h := holders
	st := readgstatus(gp) &^ gScan
	switch {
	case h.Busy, h.Found.Where != Nobody, st == gIdle, st == gDead, st == gDeadExtra:
		return
	}
	var here byte
	bounds := (*[2]uintptr)(gp)
	if sp := uintptr(unsafe.Pointer(&here)); bounds[0] <= sp && sp < bounds[1] {
		return // this one
	}
	held := h.look(gp)
	// A function in the value may go on with a copy of what it has captured.
	for skip := 0; h.ncodes > 0 && !held; {
		n := gcallers(gp, skip, h.pcs[:])
		for _, pc := range h.pcs[:n] {
			if f := findfunc(pc - 1); f.fn != nil {
				held = held || slices.Contains(h.codes[:h.ncodes], (*runtime.Func)(f.fn).Entry())
			}
		}
		if n < len(h.pcs) {
			break
		}
		skip += n
	}
	if held {
		h.Found = Holder{Where: Goroutine}
		gcallers(gp, 0, h.Found.PCs[:])
	}
}

// Func returns the function that a goroutine is in, one of the program rather
// than one of the standard library.
func (h *Holder) Func() string {
	first := ""
	for _, pc := range h.PCs {
		if pc == 0 {
			break
		}
		f := findfunc(pc - 1)
		if f.fn == nil {
			continue
		}
		name := strings.Clone(funcname(f))
		if strings.HasPrefix(name, "runtime.") {
			continue
		}
		if first == "" {
			first = name
		}
		if path, _, _ := strings.Cut(name, "/"); strings.HasPrefix(name, "main.") || path != name && strings.Contains(path, ".") {
			return name
		}
	}
	return first
}

// The runtime has a list of all its spans, in runtime.mheap_.

//go:linkname mheap runtime.mheap_
var mheap [allSpans + 24]byte

const (
	tinyClass = 2<<1 | 1 // the runtime's tinySpanClass
	spanInUse = 1
)

func spans() []*mspan { return *(*[]*mspan)(unsafe.Pointer(&mheap[allSpans])) }

var spansFound bool

// spansKnown reports whether the list is where it is expected.
func spansKnown() bool {
	if !spansFound && allSpans > 0 && unsafe.Sizeof(uintptr(0)) == 8 {
		probe = new([3]*byte)
		ok := false
		trampoline.Stopped(func() {
			l := (*[3]uintptr)(unsafe.Pointer(&mheap[allSpans]))
			ok = l[0] != 0 && l[0]%8 == 0 && l[1] > 0 && l[1] <= l[2] && l[2] < 1<<32 && mirrored(probe) &&
				inUse(spans(), spanOfHeap(uintptr(unsafe.Pointer(probe))))
		})
		spansFound = ok
	}
	return spansFound
}

func inUse(l []*mspan, s *mspan) bool {
	for _, x := range l {
		if x == s {
			return x.state == spanInUse
		}
	}
	return false
}
