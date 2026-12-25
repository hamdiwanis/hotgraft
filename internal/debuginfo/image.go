package debuginfo

import (
	"bytes"
	"debug/elf"
	"fmt"
	"maps"
	"math"
	"path"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/objabi"
)

// image builds an ELF file with debug information, as cmd/link does (see
// cmd/link/internal/ld/dwarf.go), but for functions that are anywhere. All
// addresses are those of the program's file: a position-independent program
// is loaded somewhere else, and the image with it.
type image struct {
	x       *Exe
	abbrevs *abbrevTable

	info, line, addr, loc, ranges, frame []byte

	unitAbbrev, typesAbbrev, jumpAbbrev, oldAbbrev uint64

	// addrOf returns the address of a variable.
	addrOf func(name string) (uint64, bool)
	types  *typeCopier
}

func newImage(x *Exe, addrOf func(string) (uint64, bool), descriptors func(string) *symbol) *image {
	t := *x.abbrevs
	t.data = bytes.Clone(t.data)
	t.entries = map[uint64]abbrev{}
	for code, a := range x.abbrevs.entries {
		t.entries[code] = a
	}
	im := &image{x: x, abbrevs: &t, addrOf: addrOf, frame: x.frameHeader()}
	unit := []attrForm{{atName, formString}, {atLanguage, formData1}, {atCompDir, formString}, {atProducer, formString}}
	im.typesAbbrev = t.add(abbrev{tagCompileUnit, true, unit})
	unit = append(unit, attrForm{atStmtList, formSecOffset}, attrForm{atLowPC, formAddr}, attrForm{atRanges, formSecOffset}, attrForm{atGoPackageName, formString})
	if x.version >= 5 {
		unit = append(unit, attrForm{atAddrBase, formSecOffset})
	}
	im.unitAbbrev = t.add(abbrev{tagCompileUnit, true, unit})
	old := []attrForm{{atName, formString}, {atLowPC, formAddr}, {atHighPC, formUdata}}
	im.oldAbbrev = t.add(abbrev{tagSubprogram, false, old})
	im.jumpAbbrev = t.add(abbrev{tagSubprogram, false, append(old, attrForm{atTrampoline, formAddr})})
	if x.version >= 5 {
		// Each section has one header, whose length is set at the end.
		im.addr = []byte{0, 0, 0, 0, 5, 0, byte(x.ptrSize), 0}
		im.loc = append(bytes.Clone(im.addr), 0, 0, 0, 0)
		im.ranges = bytes.Clone(im.loc)
	}
	im.types = newTypeCopier(im, descriptors)
	return im
}

// placed is a function and where it is.
type placed struct {
	*function
	at uint64
	// first is where its entry says that it begins. If that is before at, the
	// entry takes over from another one with the same code.
	first uint64
	// locs, if it is not nil, is where a debugger looks for the first of its
	// location lists. They are not added then.
	locs *uint32
	done func(locs uint32) // called with where that is, if it is not nil
}

const rAddr = objabi.R_ADDR

// oldCode is code that nothing calls any more: it was replaced.
type oldCode struct {
	name     string
	from, to uint64 // its addresses
	target   uint64 // where the jump at its start goes, or 0
}

// addUnit adds a unit with functions of u, each at most once, and with u's
// variables and constants if data is set.
func (im *image) addUnit(u *unit, funcs []*placed, data bool) error {
	x := im.x
	start := im.beginUnit(im.unitAbbrev, u.pkg)
	im.info = le.AppendUint32(im.info, uint32(len(im.line)))
	im.info = le.AppendUint64(im.info, 0)
	im.info = le.AppendUint32(im.info, uint32(len(im.ranges)))
	im.info = append(append(im.info, u.name...), 0)
	addrBase := len(im.addr)
	if x.version >= 5 {
		im.info = le.AppendUint32(im.info, uint32(addrBase))
	}

	// The ranges are those of the code. A function that starts earlier can
	// begin in the one before it, where a debugger would look for the
	// location lists of that in this unit.
	r := &relocator{im: im, funcs: map[string]*placed{}, slots: map[string]uint64{}}
	for _, f := range funcs {
		if _, ok := r.funcs[f.name]; ok {
			return fmt.Errorf("%s is there twice", f.name)
		}
		r.funcs[f.name] = f
	}
	if x.version >= 5 {
		for _, f := range funcs {
			im.ranges = append(im.ranges, 7) // DW_RLE_start_length
			im.ranges = uleb(le.AppendUint64(im.ranges, f.at), uint64(len(f.data)))
		}
		im.ranges = append(im.ranges, 0)
	} else {
		im.ranges = append(im.ranges, bytes.Repeat([]byte{0xff}, 8)...) // a base address follows
		im.ranges = le.AppendUint64(im.ranges, 0)
		for _, f := range funcs {
			im.ranges = le.AppendUint64(im.ranges, f.at)
			im.ranges = le.AppendUint64(im.ranges, f.at+uint64(len(f.data)))
		}
		im.ranges = append(im.ranges, make([]byte, 16)...)
	}

	lines := im.beginLines(u.files)
	for _, f := range funcs {
		if err := r.function(f); err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
	}
	if data {
		if u.consts != nil {
			if err := r.apply(&im.info, u.consts); err != nil {
				return err
			}
		}
		for _, v := range u.vars {
			if known := im.variable(v); known {
				if err := r.apply(&im.info, v); err != nil {
					return err
				}
			}
		}
	}
	le.PutUint32(im.line[lines:], uint32(len(im.line)-lines-4))
	im.endUnit(start)
	return nil
}

// variable reports whether the program has the variable that v describes.
func (im *image) variable(v *symbol) bool {
	for _, rel := range v.relocs {
		if rel.typ == objabi.R_ADDR {
			_, ok := im.addrOf(rel.name)
			return ok
		}
	}
	return false
}

// addOld adds a unit that only says which code was replaced, and where the
// new code is.
func (im *image) addOld(old []oldCode) {
	if len(old) == 0 {
		return
	}
	start := im.beginUnit(im.unitAbbrev, "hotgraft/replaced")
	im.info = le.AppendUint32(im.info, uint32(len(im.line)))
	im.info = le.AppendUint64(im.info, 0)
	im.info = le.AppendUint32(im.info, uint32(len(im.ranges)))
	im.info = append(im.info, 0)
	if im.x.version >= 5 {
		im.info = le.AppendUint32(im.info, uint32(len(im.addr)))
		im.ranges = append(im.ranges, 0)
	} else {
		im.ranges = append(im.ranges, make([]byte, 16)...)
	}
	lines := im.beginLines([]string{"<autogenerated>"}) // debuggers don't look for that file
	le.PutUint32(im.line[lines:], uint32(len(im.line)-lines-4))
	for _, o := range old {
		code := im.oldAbbrev
		if o.target != 0 {
			code = im.jumpAbbrev
		}
		im.info = append(append(uleb(im.info, code), o.name...), 0)
		im.info = uleb(le.AppendUint64(im.info, o.from), o.to-o.from)
		if o.target != 0 {
			im.info = le.AppendUint64(im.info, o.target)
		}
	}
	im.endUnit(start)
}

// beginUnit starts a unit with its header and the first attributes.
func (im *image) beginUnit(code uint64, name string) (start int) {
	start = len(im.info)
	im.info = append(im.info, 0, 0, 0, 0, byte(im.x.version), 0)
	if im.x.version >= 5 {
		im.info = append(im.info, 1, byte(im.x.ptrSize), 0, 0, 0, 0) // DW_UT_compile
	} else {
		im.info = append(im.info, 0, 0, 0, 0, byte(im.x.ptrSize))
	}
	im.info = append(append(uleb(im.info, code), name...), 0)
	im.info = append(im.info, 0x16) // DW_LANG_Go
	im.info = append(im.info, ".\x00"...)
	im.info = append(append(im.info, im.x.producer...), 0)
	return start
}

func (im *image) endUnit(start int) {
	im.info = append(im.info, 0)
	le.PutUint32(im.info[start:], uint32(len(im.info)-start-4))
}

// beginLines starts a line table for these files and returns where it is.
func (im *image) beginLines(files []string) (start int) {
	v5 := im.x.version >= 5
	b := im.line
	start = len(b)
	b = append(b, 0, 0, 0, 0)
	if v5 {
		b = append(b, 5, 0, byte(im.x.ptrSize), 0)
	} else {
		b = append(b, 2, 0)
	}
	length := len(b)
	b = append(b, 0, 0, 0, 0)
	b = append(b, 1) // minimum_instruction_length
	if v5 {
		b = append(b, 1) // maximum_operations_per_instruction
	}
	b = append(b, 1, lineBase&0xff, lineRange, opcodeBase) // the first is default_is_stmt
	b = append(b, 0, 1, 1, 1, 1, 0, 0, 0, 1, 0)            // the lengths of the standard opcodes
	dirs, dirNum := []string{"."}, map[string]int{".": 0}
	type file struct {
		name string
		dir  int
	}
	var list []file
	if v5 {
		list = append(list, file{"?", 0}) // numbers start at 1
	}
	for i, f := range files {
		if f == "" {
			f = fmt.Sprintf("<missing>_%d", i)
		}
		dir := path.Dir(f)
		n, ok := dirNum[dir]
		if !ok {
			n = len(dirs)
			dirNum[dir] = n
			dirs = append(dirs, dir)
		}
		list = append(list, file{path.Base(f), n})
	}
	if v5 {
		b = append(b, 1, 1, formString) // a directory: DW_LNCT_path
		b = uleb(b, uint64(len(dirs)))
		for _, d := range dirs {
			b = append(append(b, d...), 0)
		}
		b = append(b, 2, 1, formString, 2, formUdata) // a file: DW_LNCT_path, DW_LNCT_directory_index
		b = uleb(b, uint64(len(list)))
		for _, f := range list {
			b = uleb(append(append(b, f.name...), 0), uint64(f.dir))
		}
	} else {
		for _, d := range dirs[1:] {
			b = append(append(b, d...), 0)
		}
		b = append(b, 0)
		for _, f := range list {
			b = append(uleb(append(append(b, f.name...), 0), uint64(f.dir)), 0, 0)
		}
		b = append(b, 0)
	}
	le.PutUint32(b[length:], uint32(len(b)-length-4))
	im.line = b
	return start
}

// relocator does what the linker does with the compiler's symbols of a unit.
type relocator struct {
	im    *image
	funcs map[string]*placed
	slots map[string]uint64 // of the addresses in .debug_addr
	syms  map[*symbol]int   // where the location lists and ranges of the function at hand are
}

func (r *relocator) function(f *placed) error {
	im := r.im
	r.syms = map[*symbol]int{}
	info := f.info
	if f.first != f.at {
		var err error
		if info, err = im.extend(f); err != nil {
			return err
		}
	}
	add := func(sec *[]byte, s *symbol) error {
		if s == nil {
			return nil
		}
		r.syms[s] = len(*sec)
		return r.apply(sec, s)
	}
	loc, hasLoc := f.firstLoc()
	if f.locs == nil {
		if err := add(&im.loc, f.loc); err != nil {
			return err
		}
	} else if hasLoc {
		r.syms[f.loc] = int(int64(*f.locs) - loc)
	}
	if f.done != nil {
		f.done(uint32(int64(r.syms[f.loc]) + loc))
	}
	if err := add(&im.ranges, f.ranges); err != nil {
		return err
	}
	if f.first != f.at && f.lines != nil {
		file, line, err := firstRow(f.lines.data)
		if err != nil {
			return err
		}
		im.line = appendRow(im.line, f.first, file, line)
	}
	if err := add(&im.line, f.lines); err != nil {
		return err
	}
	return add(&im.info, info)
}

// The numbers in the line table's header, as in cmd/link.
const (
	lineBase   = -4
	lineRange  = 10
	opcodeBase = 11
)

// appendRow adds a row to the line table that no breakpoint is set at. What
// follows starts as if it was not there.
func appendRow(b []byte, addr, file uint64, line int64) []byte {
	b = le.AppendUint64(append(b, 0, 9, 2), addr) // DW_LNE_set_address
	b = append(b, 6)                              // DW_LNS_negate_stmt
	b = uleb(append(b, 4), file)                  // DW_LNS_set_file
	b = sleb(append(b, 3), line-1)                // DW_LNS_advance_line
	b = append(b, 1, 6)                           // DW_LNS_copy, DW_LNS_negate_stmt
	b = uleb(append(b, 4), 1)
	return sleb(append(b, 3), 1-line)
}

// firstRow returns the file and the line of the first row that a line program
// makes.
func firstRow(b []byte) (file uint64, line int64, err error) {
	file, line = 1, 1
	for len(b) > 0 {
		op := b[0]
		b = b[1:]
		if op >= opcodeBase {
			return file, line + lineBase + int64(op-opcodeBase)%lineRange, nil
		}
		switch op {
		case 0: // extended: a length, and as many bytes
			n, k := getUleb(b)
			if k == 0 || n > uint64(len(b)-k) {
				return 0, 0, errDWARF
			}
			b = b[k+int(n):]
		case 1: // DW_LNS_copy
			return file, line, nil
		case 9: // DW_LNS_fixed_advance_pc
			b = b[min(2, len(b)):]
		case 2, 3, 4, 5: // with one number
			v, k := getUleb(b)
			if k == 0 {
				return 0, 0, errDWARF
			}
			switch op {
			case 3: // DW_LNS_advance_line
				if shift := 64 - 7*k; shift > 0 {
					v = uint64(int64(v<<shift) >> shift)
				}
				line += int64(v)
			case 4: // DW_LNS_set_file
				file = v
			}
			b = b[k:]
		}
	}
	return 0, 0, errDWARF
}

// extend returns f's entry, changed to begin at f.first instead of at f.at.
func (im *image) extend(f *placed) (*symbol, error) {
	d, err := im.x.abbrevs.parseDIE(f.info.data, 0, im.x.ptrSize)
	if err != nil {
		return nil, err
	}
	name, low, high := d.attr(atName), d.attr(atLowPC), d.attr(atHighPC)
	if name == nil || name.form != formString || low == nil || low.off < name.off || high == nil || high.off < low.off {
		return nil, errDWARF
	}
	s := &symbol{name: f.info.name, relocs: slices.Clone(f.info.relocs)}
	found := false
	for i := range s.relocs {
		if s.relocs[i].off == low.off && s.relocs[i].name == f.name {
			s.relocs[i].first, found = true, true
		}
	}
	if !found {
		return nil, errDWARF
	}
	data := f.info.data
	size := data[high.off:high.end] // in version 4 an address, relocated too
	if high.form == formUdata {
		size = uleb(nil, high.num(data)+f.at-f.first)
	} else if high.form != formAddr {
		return nil, errDWARF
	}
	// Delve sets a breakpoint at a function by name in all that have the name,
	// and fails when two of them are the same code. So this one has another,
	// which looks the same.
	const invisible = "\u200b"
	s.data = slices.Concat(data[:name.end-1], []byte(invisible), data[name.end-1:high.off], size, data[high.end:])
	moved := func(off int) int {
		if off >= high.end {
			off += len(size) - (high.end - high.off)
		}
		if off >= name.end {
			off += len(invisible)
		}
		return off
	}
	for i := range s.relocs {
		rel := &s.relocs[i]
		rel.off = moved(rel.off)
		if rel.to == f.info { // a type parameter
			rel.to, rel.add = s, int64(moved(int(rel.add)))
		}
	}
	return s, nil
}

// apply appends s to the section sec.
func (r *relocator) apply(sec *[]byte, s *symbol) error {
	im := r.im
	start := len(*sec)
	*sec = append(*sec, s.data...)
	for _, rel := range s.relocs {
		if rel.off+rel.size > len(s.data) {
			return errDWARF
		}
		at := (*sec)[start+rel.off : start+rel.off+rel.size]
		switch rel.typ {
		case objabi.R_USETYPE:
		case objabi.R_ADDR:
			var addr uint64
			if f, ok := r.funcs[rel.name]; ok {
				addr = f.at
				if rel.first {
					addr = f.first
				}
			} else if addr, ok = im.addrOf(rel.name); !ok {
				return fmt.Errorf("no address of %s", rel.name)
			}
			if rel.size != 8 {
				return errDWARF
			}
			le.PutUint64(at, addr+uint64(rel.add))
		default:
			// R_DWTXTADDR_U1 to U4, which have other numbers in each release:
			// the index of a function's address, in that many bytes. hgo may
			// be built with another release than the program.
			if rel.typ <= objabi.R_DWARFSECREF || rel.size > 4 {
				return fmt.Errorf("%w: relocation %d", errDWARF, rel.typ)
			}
			f, ok := r.funcs[rel.name]
			if !ok {
				return fmt.Errorf("no address of %s", rel.name)
			}
			key, addr := rel.name, f.at
			if rel.first {
				key, addr = "first "+key, f.first
			}
			slot, ok := r.slots[key]
			if !ok {
				slot = uint64(len(r.slots))
				r.slots[key] = slot
				im.addr = le.AppendUint64(im.addr, addr)
			}
			if slot >= 1<<(7*rel.size) {
				return fmt.Errorf("%w: too many functions", errDWARF)
			}
			for i := range at {
				at[i] = byte(slot) | 0x80
				slot >>= 7
			}
			at[len(at)-1] &^= 0x80
		case objabi.R_DWARFSECREF:
			if rel.size != 4 {
				return errDWARF
			}
			if rel.to != nil {
				to, ok := r.syms[rel.to]
				if !ok {
					return fmt.Errorf("%w: reference to %q", errDWARF, rel.name)
				}
				le.PutUint32(at, uint32(to+int(rel.add)))
				continue
			}
			name, ok := strings.CutPrefix(rel.name, "go:info.")
			if !ok || sec != &im.info || rel.add != 0 {
				return fmt.Errorf("%w: reference to %q", errDWARF, rel.name)
			}
			im.types.use(name, start+rel.off)
		}
	}
	return nil
}

// frameHeader returns the start of .debug_frame, which says how to unwind
// from a function's first instruction.
func (x *Exe) frameHeader() []byte {
	sp, lr := frameRegs(x.machine)
	b := make([]byte, 4, 40)
	b = append(b, 0xff, 0xff, 0xff, 0xff, 3, 0, 1) // the header's id, version, no augmentation, code alignment
	b = sleb(b, -4)                                // data alignment
	b = append(b, lr, 0x0c, sp)                    // return address, DW_CFA_def_cfa
	size := 16                                     // as the linker has it
	if x.machine == elf.EM_AARCH64 {
		size = 32
		b = append(b, 0, 0x08, lr, 0x14, sp, 0) // DW_CFA_same_value, DW_CFA_val_offset
	} else {
		b = append(b, 8, 0x05, lr, 2) // DW_CFA_offset_extended
	}
	b = append(b, make([]byte, 4+size-len(b))...)
	le.PutUint32(b, uint32(size))
	return b
}

func frameRegs(m elf.Machine) (sp, lr byte) {
	if m == elf.EM_AARCH64 {
		return 31, 30
	}
	return 7, 16
}

// appendFrame appends how to unwind from anywhere in a function. pcsp is the
// compiler's table of the stack pointer's distance from where it was.
func appendFrame(b []byte, m elf.Machine, addr, size uint64, pcsp []byte, top bool) []byte {
	_, lr := frameRegs(m)
	arm := m == elf.EM_AARCH64
	start := len(b)
	b = append(b, 0, 0, 0, 0, 0, 0, 0, 0)
	b = le.AppendUint64(le.AppendUint64(b, addr), size)
	if arm && top {
		b = append(b, 0x07, lr) // DW_CFA_undefined
	}
	quantum := uint64(1)
	if arm {
		quantum = 4
	}
	pc, value := uint64(0), int64(-1)
	for first := true; ; first = false {
		d, n := getUleb(pcsp)
		if n == 0 || d == 0 && !first {
			break
		}
		pcsp = pcsp[n:]
		value += int64(d>>1) ^ -int64(d&1)
		if d, n = getUleb(pcsp); n == 0 {
			break
		}
		pcsp = pcsp[n:]
		next := pc + d*quantum
		if next == size {
			next-- // the entry covers up to its last instruction
		}
		cfa := value
		if !arm {
			cfa += 8
		} else if !top {
			if value > 0 {
				b = sleb(append(b, 0x11, lr), cfa/4) // DW_CFA_offset_extended_sf
			} else {
				b = append(b, 0x08, lr) // DW_CFA_same_value
			}
		}
		b = sleb(append(b, 0x13), -cfa/4) // DW_CFA_def_cfa_offset_sf
		switch delta := next - pc; {
		case delta < 0x40:
			b = append(b, 0x40+byte(delta))
		case delta <= math.MaxUint8:
			b = append(b, 0x02, byte(delta))
		case delta <= math.MaxUint16:
			b = le.AppendUint16(append(b, 0x03), uint16(delta))
		default:
			b = le.AppendUint32(append(b, 0x04), uint32(delta))
		}
		pc += d * quantum
	}
	for (len(b)-start)%8 != 0 {
		b = append(b, 0)
	}
	le.PutUint32(b[start:], uint32(len(b)-start-4))
	return b
}

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }

// write finishes the image and writes it to the new file path.
func (im *image) write(path string) error {
	if err := im.types.place(); err != nil {
		return err
	}
	secs := []section{{"debug_abbrev", im.abbrevs.bytes()}, {"debug_info", im.info}, {"debug_line", im.line}, {"debug_frame", im.frame}}
	if im.x.version >= 5 {
		for _, b := range [][]byte{im.addr, im.loc, im.ranges} {
			le.PutUint32(b, uint32(len(b)-4))
		}
		secs = append(secs, section{"debug_addr", im.addr}, section{"debug_loclists", im.loc}, section{"debug_rnglists", im.ranges})
	} else {
		secs = append(secs, section{"debug_loc", im.loc}, section{"debug_ranges", im.ranges})
	}
	return writeImage(path, im.x.machine, secs)
}
