package diff

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
)

// Importers read in a package's export data where the parameters of its
// functions go, and those of functions of other packages that they may reach
// through it. This reads that much of the format, which internal/pkgbits
// describes: sections of numbered elements, each with a table of the elements
// it refers to, followed by numbers. It is quicker than waiting for Leaks,
// which has the functions of the package itself only.

// Weaker reports whether importers may count on something about a function in
// the export data old (build.ExportData) that is no longer so in now. If it
// can't read them, it says yes.
func Weaker(old, now []byte) bool {
	was, err1 := readNotes(old)
	is, err2 := readNotes(now)
	if err1 != nil || err2 != nil {
		return true
	}
	for name, n := range is {
		if o, ok := was[name]; ok && n.weaker(o) {
			return true
		}
	}
	return false
}

// notes is what the export data says about a function, or about a type and its
// methods, besides their types: numbers, of which some stand for the note of a
// parameter. Others may look like one, but no note is missed.
type notes struct {
	numbers []uint64
	note    map[uint64]string
}

func (n notes) weaker(old notes) bool {
	if len(n.numbers) != len(old.numbers) {
		return true // something else about it changed
	}
	for i := range n.numbers {
		now, ok1 := n.note[n.numbers[i]]
		was, ok2 := old.note[old.numbers[i]]
		if ok1 && ok2 && weakerNote(was, now) {
			return true
		}
	}
	return false
}

// weakerNote compares two notes. The bytes after the prefix are for the heap,
// for being written to, for being called, and for each result: 0 if the
// parameter does not go there, and otherwise 1 more than how many times it is
// dereferenced on the way. A parameter without a note goes to the heap.
func weakerNote(was, now string) bool {
	old, had := strings.CutPrefix(was, notePrefix)
	leaks, has := strings.CutPrefix(now, notePrefix)
	if !had || !has {
		return had
	}
	at := func(i int) byte { // as the note was, for i
		if i < len(old) {
			return old[i]
		}
		return 0
	}
	for i := range len(leaks) {
		covers := func(b byte) bool { return b != 0 && b <= leaks[i] }
		// Nothing depends on what is written to (build.DevGCFlags).
		if i != 1 && leaks[i] != 0 && !covers(at(i)) && !covers(at(0)) {
			return true
		}
	}
	return false
}

const notePrefix = "esc:"

// The sections of the export data that matter here.
const (
	sectionString = 0
	sectionPkg    = 3
	sectionName   = 4
	sectionObjExt = 7
	sections      = 10
)

// readNotes returns the notes by the names of the functions and types.
func readNotes(export []byte) (out map[string]notes, err error) {
	defer func() {
		if e := recover(); e != nil {
			err = fmt.Errorf("export data: %v", e)
		}
	}()
	_, data, _ := bytes.Cut(export, []byte("\n$$B\n"))
	if len(data) == 0 || data[0] != 'u' && data[0] != 'p' { // p from Go 1.28
		return nil, fmt.Errorf("export data: unknown format")
	}
	data = data[1:]
	next := func() uint32 {
		n := binary.LittleEndian.Uint32(data)
		data = data[4:]
		return n
	}
	if version := next(); version == 0 || next() != 0 { // the flags
		return nil, fmt.Errorf("export data: unknown version")
	}
	var last [sections]uint32 // the first element after each section
	for i := range last {
		last[i] = next()
	}
	ends := make([]uint32, last[sections-1])
	for i := range ends {
		ends[i] = next()
	}
	if len(data) < int(ends[len(ends)-1]) {
		return nil, fmt.Errorf("export data: too short")
	}
	bounds := func(section int) (from, to uint64) {
		if section > 0 {
			from = uint64(last[section-1])
		}
		return from, uint64(last[section])
	}
	raw := func(section int, i uint64) []byte {
		from, to := bounds(section)
		if i += from; i >= to {
			panic("bad index")
		}
		start := uint32(0)
		if i > 0 {
			start = ends[i-1]
		}
		return data[start:ends[i]]
	}
	type ref struct{ section, i uint64 }
	element := func(section int, i uint64) (refs []ref, numbers []uint64) {
		for b := raw(section, i); len(b) > 0; {
			v, n := binary.Uvarint(b)
			if n <= 0 {
				panic("bad number")
			}
			numbers, b = append(numbers, v), b[n:]
		}
		n := numbers[0]
		for r := range slices.Chunk(numbers[1:1+2*n], 2) {
			refs = append(refs, ref{r[0], r[1]})
		}
		return refs, numbers[1+2*n:]
	}

	out = map[string]notes{}
	from, to := bounds(sectionObjExt)
	for i := range to - from {
		// Names have the same numbers as what they are for: first the
		// package, then the name in it.
		refs, numbers := element(sectionName, i)
		pkg, name := refs[numbers[0]], refs[numbers[1]]
		if pkg.section != sectionPkg || name.section != sectionString {
			panic("not a name")
		}
		pkgRefs, pkgNumbers := element(sectionPkg, pkg.i)
		x := notes{note: map[uint64]string{}}
		refs, x.numbers = element(sectionObjExt, i)
		for j, r := range refs {
			if r.section == sectionString {
				if s := string(raw(sectionString, r.i)); s == "" || strings.HasPrefix(s, notePrefix) {
					x.note[uint64(j)] = s
				}
			}
		}
		out[string(raw(sectionString, pkgRefs[pkgNumbers[0]].i))+"."+string(raw(sectionString, name.i))] = x
	}
	return out, nil
}
