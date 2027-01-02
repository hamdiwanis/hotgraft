package heap

import (
	"slices"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// Snapshot is what the memory of the program had in it when main began: a copy
// of all variables and a checksum of each block of the heap. Nothing moves in the
// memory of a Go program, so a value is as its initialization left it if, and only
// if, all that it is made of still has the same contents. What the source looks
// like, or whether the value was changed by reflection, does not matter.
type Snapshot struct {
	vars []memory // sorted
	// A hash table with a pair for each block: its address and the checksum. The
	// blocks for very small values are shared by several, and more come later. So
	// these have two pairs, for each of their two words, with the word itself.
	blocks [][2]uintptr
	n      int
	full   bool
}

// memory is a copy of a part of memory.
type memory struct {
	at   uintptr
	data []byte
}

// TakeSnapshot copies the parts vars of memory, which are variables, and looks at
// the heap. It stops the world.
func TakeSnapshot(vars [][2]uintptr) (*Snapshot, error) {
	if !spansKnown() {
		return nil, errVersion
	}
	s := &Snapshot{}
	for _, v := range vars {
		if v[0] < v[1] {
			s.vars = append(s.vars, memory{v[0], make([]byte, v[1]-v[0])})
		}
	}
	s.sort()
	n := 0
	count := func() {
		n = 0
		for _, span := range spans() {
			if span.state == spanInUse {
				n += int(span.count)
				if span.class == tinyClass {
					n += int(span.count)
				}
			}
		}
	}
	trampoline.Stopped(count)
	for {
		s.blocks, s.n, s.full = make([][2]uintptr, tableSize(n+n/8)), 0, false
		trampoline.Stopped(func() {
			for _, m := range s.vars {
				copy(m.data, bytesAt(m.at, uintptr(len(m.data))))
			}
			own := uintptr(unsafe.Pointer(&s.blocks[0]))
			for _, span := range spans() {
				if span.state != spanInUse || span.start == own {
					continue
				}
				for i := range uintptr(span.count) {
					if !isFree(span, i) {
						s.put(span, span.start+i*span.size)
					}
				}
			}
			if s.full {
				count()
			}
		})
		if !s.full {
			return s, nil
		}
	}
}

// tableSize is the size of a table that has room for n pairs.
func tableSize(n int) int { return max(1<<10, n+n/2) }

func bytesAt(p, n uintptr) []byte { return unsafe.Slice(*(**byte)(unsafe.Pointer(&p)), n) }

func (s *Snapshot) sort() {
	slices.SortFunc(s.vars, func(a, b memory) int {
		if a.at < b.at {
			return -1
		}
		return 1
	})
}

// reserve makes room for n more blocks.
func (s *Snapshot) reserve(n int) {
	if s.n+2*n <= len(s.blocks)*2/3 {
		return
	}
	old := s.blocks
	s.blocks, s.n = make([][2]uintptr, tableSize(s.n+2*n)), 0
	for _, b := range old {
		if b[0] != 0 {
			s.set(b[0], b[1])
		}
	}
}

// slot returns where p is in the table, or where it would be.
func (s *Snapshot) slot(p uintptr) int {
	i := int(p * hashBy >> 20 % uintptr(len(s.blocks)))
	for s.blocks[i][0] != 0 && s.blocks[i][0] != p {
		if i++; i == len(s.blocks) {
			i = 0
		}
	}
	return i
}

func (s *Snapshot) set(p, sum uintptr) {
	i := s.slot(p)
	if s.blocks[i][0] == 0 {
		if s.n >= len(s.blocks)*3/4 {
			s.full = true
			return
		}
		s.n++
	}
	s.blocks[i] = [2]uintptr{p, sum}
}

// put notes the contents of the block at b of span.
func (s *Snapshot) put(span *mspan, b uintptr) {
	if span.class == tinyClass {
		s.set(b, word(b))
		s.set(b+8, word(b+8))
		return
	}
	s.set(b, checksum(b, span.size))
}

// checksum is of the n bytes at p, a multiple of eight.
func checksum(p, n uintptr) uintptr {
	sum := n
	for _, w := range unsafe.Slice(*(**uint64)(unsafe.Pointer(&p)), n/8) {
		sum = (sum ^ uintptr(w)) * hashBy
		sum ^= sum >> 29
	}
	return sum
}

// Has reports whether the size bytes at p have what they had. In a block of the
// heap, all of it must.
func (s *Snapshot) Has(p, size uintptr) bool {
	span := spanOfHeap(p)
	if span == nil {
		return s.variable(p, size)
	}
	b := objBase(span, p)
	if span.class != tinyClass {
		e := &s.blocks[s.slot(b)]
		return e[0] == b && e[1] == checksum(b, span.size)
	}
	for q := p; q < min(p+size, b+16); q++ {
		e := &s.blocks[s.slot(q&^7)]
		if e[0] == 0 || (e[1]^word(q&^7))>>(q%8*8)&0xff != 0 {
			return false
		}
	}
	return true
}

// find returns the copy of the size bytes at p, which are of variables.
func (s *Snapshot) find(p, size uintptr) []byte {
	i, j := 0, len(s.vars)
	for i < j {
		if m := (i + j) / 2; s.vars[m].at+uintptr(len(s.vars[m].data)) <= p {
			i = m + 1
		} else {
			j = m
		}
	}
	if i == len(s.vars) || p < s.vars[i].at || p-s.vars[i].at+size > uintptr(len(s.vars[i].data)) {
		return nil
	}
	return s.vars[i].data[p-s.vars[i].at:][:size]
}

func (s *Snapshot) variable(p, size uintptr) bool {
	was := s.find(p, size)
	return was != nil && string(was) == string(bytesAt(p, size))
}

// Set tells that the size bytes at p, of a variable or of a value that is on the
// heap, now are as their initialization leaves them: as those at from.
func (s *Snapshot) Set(p, from, size uintptr) {
	if was := s.find(p, size); was != nil {
		copy(was, bytesAt(from, size))
	} else if span := spanOfHeap(p); span != nil {
		s.reserve(1)
		s.put(span, objBase(span, p))
	}
}

// Add adds the variables in the parts vars, which a patch has brought and
// initialized, and all that they lead to. pointers is as in Image. Nothing else
// may know of them yet. What the program had before and a new variable points to
// has to be as it was.
func (s *Snapshot) Add(vars [][2]uintptr, pointers [][3]uintptr) {
	for _, v := range vars {
		if v[0] < v[1] && s.find(v[0], v[1]-v[0]) == nil {
			s.vars = append(s.vars, memory{v[0], slices.Clone(bytesAt(v[0], v[1]-v[0]))})
		}
	}
	s.sort()
	h := &Holders{adds: s}
	for h.grow(1 << 12); ; {
		s.reserve(cap(h.queue) * 2)
		trampoline.Stopped(func() {
			h.reset()
			for _, d := range pointers {
				for p := d[0]; p+8 <= d[1]; p += 8 {
					if marked(d[2], (p-d[0])/8) {
						h.loose(word(p))
					}
				}
			}
			h.follow()
		})
		if !h.Grow() {
			return
		}
	}
}
