package debuginfo

import (
	"debug/elf"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
)

// Exe is a program that hgo has built, with what its debug information says.
type Exe struct {
	path    string
	machine elf.Machine
	ptrSize int
	version int // of DWARF

	secs     map[string][]byte // .debug_*, without the name's first character
	abbrevs  *abbrevTable      // of the Go code, with ours added
	goTable  int               // where it is in the file's .debug_abbrev
	hidden   uint64            // code of a hidden unit
	units    []*exeUnit
	types    map[string]uint32 // offsets of the types in .debug_info, by name
	typesOff map[uint32]bool   // the same offsets
	producer string            // as in every unit of Go code

	syms    map[string]elf.Symbol
	funcAt  map[uint64]string // names of the functions, by address
	entries []uint64          // of all functions, sorted
	text    []elf.ProgHeader
	file    *os.File

	infoAt int // where .debug_info is in the file that Split writes
}

// exeUnit is a compilation unit of Go code in the program.
type exeUnit struct {
	unitHeader
	pkg   string
	funcs []exeFunc
}

type exeFunc struct {
	addr uint64
	locs uint32 // the lowest offset in the section with location lists that it refers to
}

// OpenExe reads the debug information of the program at path. Close closes it.
func OpenExe(path string) (_ *Exe, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			f.Close()
		}
	}()
	ef, err := elf.NewFile(f)
	if err != nil {
		return nil, err
	}
	x := &Exe{path: path, machine: ef.Machine, ptrSize: 8, secs: map[string][]byte{}, types: map[string]uint32{}, typesOff: map[uint32]bool{},
		syms: map[string]elf.Symbol{}, funcAt: map[uint64]string{}, goTable: -1, file: f}
	if ef.Class != elf.ELFCLASS64 || ef.Data != elf.ELFDATA2LSB {
		return nil, fmt.Errorf("not a 64-bit little-endian program")
	}
	for _, s := range ef.Sections {
		if strings.HasPrefix(s.Name, ".debug_") {
			if s.Flags&elf.SHF_COMPRESSED != 0 {
				return nil, fmt.Errorf("its debug information is compressed")
			}
			if x.secs[s.Name[1:]], err = s.Data(); err != nil {
				return nil, err
			}
		}
	}
	if len(x.secs["debug_info"]) == 0 {
		return nil, fmt.Errorf("it has no debug information")
	}
	for _, p := range ef.Progs {
		if p.Type == elf.PT_LOAD && p.Flags&elf.PF_X != 0 {
			x.text = append(x.text, p.ProgHeader)
		}
	}
	syms, err := ef.Symbols()
	if err != nil {
		return nil, err
	}
	for _, s := range syms {
		if s.Section == elf.SHN_UNDEF || s.Name == "" {
			continue
		}
		x.syms[s.Name] = s
		if elf.ST_TYPE(s.Info) == elf.STT_FUNC && s.Size > 0 {
			x.funcAt[s.Value] = s.Name
			x.entries = append(x.entries, s.Value)
		}
	}
	slices.Sort(x.entries)
	x.entries = slices.Compact(x.entries)
	if err := x.readUnits(); err != nil {
		return nil, err
	}
	return x, nil
}

func (x *Exe) Close() error { return x.file.Close() }

// readUnits finds the units of Go code, their functions and all types.
func (x *Exe) readUnits() error {
	info := x.secs["debug_info"]
	heads, err := parseUnits(info)
	if err != nil {
		return err
	}
	tables := map[int]*abbrevTable{}
	for _, u := range heads {
		if u.die >= u.end {
			continue
		}
		t, ok := tables[u.abbrevs]
		if !ok {
			if u.abbrevs > len(x.secs["debug_abbrev"]) {
				return errDWARF
			}
			if t, err = parseAbbrevs(x.secs["debug_abbrev"][u.abbrevs:]); err != nil {
				return err
			}
			tables[u.abbrevs] = t
		}
		d, err := t.parseDIE(info, u.die, x.ptrSize)
		if err != nil {
			if x.goTable >= 0 && u.abbrevs != x.goTable {
				continue // C code, in a form of DWARF not needed here
			}
			return err
		}
		lang := d.attr(atLanguage)
		if d.tag != tagCompileUnit || lang == nil || lang.num(info) != 0x16 { // DW_LANG_Go
			continue
		}
		if x.goTable < 0 {
			x.goTable, x.abbrevs, x.version = u.abbrevs, t, u.version
		}
		if u.abbrevs != x.goTable || u.version != x.version {
			return fmt.Errorf("%w: units of Go code differ", errDWARF)
		}
		eu := &exeUnit{unitHeader: u, pkg: d.str(info, atName)}
		x.units = append(x.units, eu)
		if p := d.str(info, atProducer); p != "" && x.producer == "" {
			x.producer = p
		}
		base := 0
		if v := d.attr(atAddrBase); v != nil {
			base = int(v.num(info))
		}
		for off := d.end; off < u.end; {
			c, err := t.parseDIE(info, off, x.ptrSize)
			if err != nil {
				return err
			}
			if c.code == 0 {
				break
			}
			var fn *exeFunc
			switch c.tag {
			case tagSubprogram:
				if low := c.attr(atLowPC); low != nil {
					addr := low.num(info)
					if low.form == formAddrx {
						at := base + int(addr)*x.ptrSize
						if at+x.ptrSize > len(x.secs["debug_addr"]) {
							return errDWARF
						}
						addr = le.Uint64(x.secs["debug_addr"][at:])
					}
					fn = &exeFunc{addr: addr}
				}
			case tagVariable, tagConstant:
			default:
				if name := c.str(info, atName); name != "" {
					// A typedef comes after what it refers to.
					x.types[name] = uint32(off)
					x.typesOff[uint32(off)] = true
				}
			}
			var visit func(*die) error
			if fn != nil {
				known := false
				visit = func(d *die) error {
					if v := d.attr(atLocation); v != nil && (v.form == formSecOffset || v.form == formData4) {
						if at := uint32(v.num(info)); !known || at < fn.locs {
							fn.locs, known = at, true
						}
					}
					return nil
				}
			}
			if off, err = t.skip(info, c, x.ptrSize, visit); err != nil {
				return err
			}
			if fn != nil {
				eu.funcs = append(eu.funcs, *fn)
			}
		}
	}
	if x.goTable < 0 {
		return fmt.Errorf("it has no debug information of Go code")
	}
	x.hidden = x.abbrevs.add(abbrev{tag: tagPartialUnit, attrs: []attrForm{{atHidden, formBlock4}}})
	return nil
}

// code returns the n bytes of code at addr. f is the program's file.
func (x *Exe) code(f *os.File, addr uint64, n int) ([]byte, error) {
	for _, p := range x.text {
		if addr >= p.Vaddr && addr+uint64(n) <= p.Vaddr+p.Filesz {
			b := make([]byte, n)
			_, err := f.ReadAt(b, int64(p.Off+addr-p.Vaddr))
			return b, err
		}
	}
	return nil, fmt.Errorf("no code at %#x", addr)
}

// hide returns what makes a debugger skip the unit u, and the offset in
// .debug_info where it goes. The unit then consists of one entry that has the
// rest as a block of data. Types in it can still be referred to.
func (x *Exe) hide(u unitHeader) (at int, b []byte) {
	b = uleb(nil, x.hidden)
	return u.die, le.AppendUint32(b, uint32(u.end-u.die-len(b)-4))
}

// Split moves the debug information of the packages own out of the program,
// into the new file base. An exe can't be changed once it runs, but the list
// of files that a debugger looks at in addition can, see Dynamic. dynamic is
// the name of the program's variable with the address of that list (as in
// .dynamic, two words for each entry).
//
// The program itself does not change: the parts of the file that change are
// only for debuggers.
func (x *Exe) Split(base string, own map[string]bool, dynamic string) error {
	dyn, ok := x.syms[dynamic]
	if !ok {
		return fmt.Errorf("the program has no variable %s", dynamic)
	}
	info := slices.Clone(x.secs["debug_info"])
	type change struct {
		at int
		b  []byte
	}
	var inExe []change
	// Units of C code keep their table, and stay in the program.
	heads, err := parseUnits(info)
	if err != nil {
		return err
	}
	goUnits := map[int]*exeUnit{}
	for _, u := range x.units {
		goUnits[u.off] = u
	}
	for _, u := range heads {
		g := goUnits[u.off]
		if u.die+5 > u.end {
			return errDWARF
		}
		at, hide := x.hide(u)
		if g != nil && own[g.pkg] {
			// The table with our entry goes behind the others.
			table := le.AppendUint32(nil, uint32(len(x.secs["debug_abbrev"])))
			inExe = append(inExe, change{at, hide}, change{u.abbrevPos, table})
		} else {
			copy(info[at:], hide)
		}
		le.PutUint32(info[u.abbrevPos:], 0)
	}
	if len(inExe) == 0 {
		return errDWARF
	}

	abbrevs := x.abbrevs.bytes()
	x.infoAt = elfHeaderSize + len(abbrevs)
	secs := []section{{"debug_abbrev", abbrevs}, {"debug_info", info}, {"debug_frame", x.frameHeader()}}
	for _, name := range []string{"debug_line", "debug_addr", "debug_loclists", "debug_rnglists", "debug_loc", "debug_ranges"} {
		if b, ok := x.secs[name]; ok {
			secs = append(secs, section{name, b})
		}
	}
	if err := writeImage(base, x.machine, secs); err != nil {
		return err
	}

	f, err := os.OpenFile(x.path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	return x.edit(f, dyn.Value, func(infoOff int64) error {
		for _, c := range inExe {
			if _, err := f.WriteAt(c.b, infoOff+int64(c.at)); err != nil {
				return err
			}
		}
		return nil
	})
}

// edit gives the program's file new section headers: .debug_abbrev has our
// table too, and .dynamic is at addr. change is called with the position of
// .debug_info.
//
// A debugger takes the address of the dynamic linker's list of loaded files
// from the section .dynamic. The system and the dynamic linker don't look at
// sections, only at the program headers.
func (x *Exe) edit(f *os.File, addr uint64, change func(infoOff int64) error) error {
	head := make([]byte, 64)
	if _, err := f.ReadAt(head, 0); err != nil {
		return err
	}
	const size = 64 // of a section header
	off, num, strndx := int64(le.Uint64(head[40:])), int(le.Uint16(head[60:])), int(le.Uint16(head[62:]))
	if le.Uint16(head[58:]) != size || num == 0 || strndx >= num {
		return fmt.Errorf("unexpected ELF section headers")
	}
	table := make([]byte, num*size)
	if _, err := f.ReadAt(table, off); err != nil {
		return err
	}
	header := func(i int) []byte { return table[i*size : (i+1)*size] }
	read := func(h []byte) ([]byte, error) {
		b := make([]byte, le.Uint64(h[32:]))
		_, err := f.ReadAt(b, int64(le.Uint64(h[24:])))
		return b, err
	}
	names, err := read(header(strndx))
	if err != nil {
		return err
	}
	name := func(h []byte) string {
		s := names[min(int(le.Uint32(h)), len(names)):]
		n := slices.Index(s, 0)
		return string(s[:max(n, 0)])
	}
	end, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return err
	}
	var tail []byte
	place := func(h, b []byte) {
		for (end+int64(len(tail)))%8 != 0 {
			tail = append(tail, 0)
		}
		le.PutUint64(h[24:], uint64(end+int64(len(tail))))
		le.PutUint64(h[32:], uint64(len(b)))
		tail = append(tail, b...)
	}
	dynName := uint32(len(names))
	names = append(names, ".dynamic\x00"...)
	realName := uint32(len(names))
	names = append(names, ".dynamic.real\x00"...)
	infoOff := int64(-1)
	for i := range num {
		h := header(i)
		switch name(h) {
		case ".debug_abbrev":
			place(h, append(slices.Clone(x.secs["debug_abbrev"]), x.abbrevs.bytes()...))
		case ".debug_info":
			infoOff = int64(le.Uint64(h[24:]))
		case ".dynamic":
			le.PutUint32(h, realName)
		}
	}
	if infoOff < 0 {
		return errDWARF
	}
	place(header(strndx), names)
	h := make([]byte, size)
	le.PutUint32(h, dynName)
	le.PutUint32(h[4:], uint32(elf.SHT_NOBITS))
	le.PutUint64(h[8:], uint64(elf.SHF_ALLOC|elf.SHF_WRITE))
	le.PutUint64(h[16:], addr)
	le.PutUint64(h[32:], 4*uint64(x.ptrSize))
	le.PutUint64(h[48:], uint64(x.ptrSize))
	table = append(table, h...)
	for (end+int64(len(tail)))%8 != 0 {
		tail = append(tail, 0)
	}
	le.PutUint64(head[40:], uint64(end+int64(len(tail))))
	le.PutUint16(head[60:], uint16(num+1))
	tail = append(tail, table...)
	if _, err := f.WriteAt(tail, end); err != nil {
		return err
	}
	// Nothing refers to what is new up to here.
	if _, err := f.WriteAt(head, 0); err != nil {
		return err
	}
	return change(infoOff)
}

const elfHeaderSize = 64

type section struct {
	name string // without the dot
	data []byte
}

// writeImage writes an ELF file that has only these sections. The first begins
// right after the header, and each after the one before.
func writeImage(path string, machine elf.Machine, secs []section) error {
	names := []byte{0}
	head := make([]byte, elfHeaderSize)
	copy(head, "\x7fELF\x02\x01\x01")
	le.PutUint16(head[16:], uint16(elf.ET_DYN))
	le.PutUint16(head[18:], uint16(machine))
	le.PutUint32(head[20:], 1)
	le.PutUint16(head[52:], 64)
	le.PutUint16(head[54:], 56)
	le.PutUint16(head[58:], 64)
	le.PutUint16(head[60:], uint16(len(secs)+2))
	le.PutUint16(head[62:], uint16(len(secs)+1))
	table := make([]byte, 64)
	off := uint64(len(head))
	add := func(name string, typ elf.SectionType, n int) {
		h := make([]byte, 64)
		le.PutUint32(h, uint32(len(names)))
		names = append(append(names, name...), 0)
		le.PutUint32(h[4:], uint32(typ))
		le.PutUint64(h[24:], off)
		le.PutUint64(h[32:], uint64(n))
		le.PutUint64(h[48:], 1)
		table = append(table, h...)
		off += uint64(n)
	}
	for _, s := range secs {
		add("."+s.name, elf.SHT_PROGBITS, len(s.data))
	}
	strtab := ".shstrtab"
	add(strtab, elf.SHT_STRTAB, len(names)+len(strtab)+1)
	le.PutUint64(head[40:], off)

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	write := func(b []byte) {
		if err == nil {
			_, err = f.Write(b)
		}
	}
	write(head)
	for _, s := range secs {
		write(s.data)
	}
	write(names)
	write(table)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(path)
	}
	return err
}
