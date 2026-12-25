package debuginfo

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/constants"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/abi"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/archive"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/objabi"
)

// Object is what a compiled package says about itself for debuggers: the
// compiler writes the DWARF of each function next to its code, and leaves the
// addresses and the references to types to the linker.
type Object struct {
	pkg   string // symbol prefix, unescaped: "main" or the import path
	units []*unit
	funcs map[string]*function // by the name goloader gives them
	types map[string]*symbol   // the type descriptors in it, by symbol name
}

// unit is one object file in a package's archive. The numbers of files in
// the line tables are those of its list.
type unit struct {
	pkg      string
	files    []string
	producer string
	name     string    // the package's name
	consts   *symbol   // DIEs of the package's constants, or nil
	vars     []*symbol // DIEs of its variables
	funcs    []*function
}

// symbol is a piece of data and what a linker has to fill in.
type symbol struct {
	name   string
	data   []byte
	relocs []reloc
}

type reloc struct {
	off, size int
	typ       objabi.RelocType // but see apply for the ones after R_DWARFSECREF
	add       int64
	first     bool    // see image.extend
	name      string  // of the symbol it refers to
	to        *symbol // the symbol itself, if it is debug information or a name in the same object
}

type function struct {
	symbol // the code
	unit   *unit
	// DIE, location lists, ranges and line program. All but info may be nil.
	info, loc, ranges, lines *symbol
	pcsp                     []byte
	topFrame                 bool
	codeID, infoID           string // see id and lineID
}

// ReadObject reads a compiled package, an object or an archive.
func ReadObject(file, pkg string) (*Object, error) {
	f, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	a, err := archive.Parse(f, false)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	o := &Object{pkg: pkg, funcs: map[string]*function{}, types: map[string]*symbol{}}
	var readers []*goobj.Reader
	firstType := 0
	for _, e := range a.Entries {
		if e.Type != archive.EntryGoObj {
			continue
		}
		var ok bool
		if release := goRelease.FindString(string(e.Obj.TextHeader)); release == "" {
			return nil, fmt.Errorf("%s: no Go version", file)
		} else if firstType, ok = firstBuiltinType[release]; !ok {
			return nil, fmt.Errorf("%s: unknown version %s", file, release)
		}
		r, err := newReader(f, e.Obj.Offset, e.Obj.Size)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		readers = append(readers, r)
	}
	internal := map[string]bool{}
	for _, r := range readers {
		for i := range numDefs(r) {
			if s := r.Sym(i); objabi.SymKind(s.Type()).IsText() && s.ABI() != abi0 {
				internal[s.Name(r)] = true
			}
		}
	}
	for _, r := range readers {
		o.read(r, firstType, internal)
	}
	return o, nil
}

// goRelease finds the release in the first line of an object, without the
// minor version.
var goRelease = regexp.MustCompile(`\bgo1\.\d+`)

// firstBuiltinType is the number of the first type in the list of what objects
// refer to by number (cmd/internal/goobj/builtinlist.go). The types are at the
// end, in the same order in each release. The list in package goobj is that of
// the release that hgo was built with, which can be another one.
var firstBuiltinType = map[string]int{
	"go1.25": 229,
	"go1.26": 230,
	"go1.27": 263,
	"go1.28": 266,
}

// builtinTypes are those types. Each is followed by the pointer to it.
var builtinTypes = []string{
	"int8", "uint8", "int16", "uint16", "int32", "uint32", "int64", "uint64", "float32", "float64",
	"complex64", "complex128", "unsafe.Pointer", "uintptr", "bool", "string", "error", "func(error) string",
}

// builtinName returns the name of the i-th thing in the list. That of a
// function is only good to compare it with others of the same release.
func builtinName(i, firstType int) string {
	switch n := i - firstType; {
	case n < 0 || n >= 2*len(builtinTypes):
		return fmt.Sprintf("builtin#%d", i)
	case n%2 == 0:
		return constants.TypePrefix + builtinTypes[n/2]
	default:
		return constants.TypePrefix + "*" + builtinTypes[n/2]
	}
}

// newReader reads the object at off in f. The methods of goobj.Reader make
// slices of what is in it without looking at its size. In a damaged object that
// would be memory of something else, which can end hgo in a way that nothing can
// recover from, so newReader checks what they go by.
func newReader(f *os.File, off, size int64) (*goobj.Reader, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if size < 0 || off < 0 || size > info.Size()-off {
		return nil, errObject
	}
	b := make([]byte, size, size+64) // the last symbol can be cut off
	if _, err := f.ReadAt(b, off); err != nil {
		return nil, err
	}
	const blocks = len(goobj.Magic) + len(goobj.FingerprintType{}) + 4 // the position of Header.Offsets
	if len(b) < blocks+4*goobj.NBlk {
		return nil, errObject
	}
	r := goobj.NewReaderFromBytes(b, false)
	if r == nil {
		return nil, errObject
	}
	before := uint32(0)
	for i := range goobj.NBlk {
		at := le.Uint32(b[blocks+4*i:])
		if at < before || int64(at) > size {
			return nil, errObject
		}
		before = at
	}
	fits := func(off uint32, n, each int) bool { return uint64(off)+uint64(n)*uint64(each) <= uint64(size) }
	for i := range numDefs(r) {
		if !fits(r.RelocOff(i, 0), r.NReloc(i), goobj.RelocSize) || !fits(r.AuxOff(i, 0), r.NAux(i), goobj.AuxSize) {
			return nil, errObject
		}
	}
	return r, nil
}

var errObject = errors.New("damaged object")

const abi0 = 0 // obj.ABI0

func numDefs(r *goobj.Reader) uint32 {
	return uint32(r.NSym() + r.NHashed64def() + r.NHasheddef() + r.NNonpkgdef())
}

// read adds what is in r. A function with the assembler's calling convention
// gets another name if internal has one with the usual convention, as in
// goloader and in the linker.
func (o *Object) read(r *goobj.Reader, firstType int, internal map[string]bool) {
	u := &unit{pkg: o.pkg}
	o.units = append(o.units, u)
	for i := range r.NFile() {
		u.files = append(u.files, strings.TrimPrefix(r.File(i), constants.FileSymPrefix))
	}
	refNames := make(map[goobj.SymRef]string, r.NRefName())
	for i := range r.NRefName() {
		n := r.RefName(i)
		refNames[n.Sym()] = n.Name(r)
	}
	ndef := numDefs(r)
	nameOf := func(i uint32) string {
		s := r.Sym(i)
		name := s.Name(r)
		if s.ABI() == abi0 && internal[name] {
			name += constants.ABI0_SUFFIX
		}
		return name
	}
	// index returns the number of a symbol, which is defined here if it is
	// below ndef.
	index := func(s goobj.SymRef) (uint32, bool) {
		switch s.PkgIdx {
		case goobj.PkgIdxSelf:
			return s.SymIdx, true
		case goobj.PkgIdxHashed64:
			return s.SymIdx + uint32(r.NSym()), true
		case goobj.PkgIdxHashed:
			return s.SymIdx + uint32(r.NSym()+r.NHashed64def()), true
		case goobj.PkgIdxNone:
			return s.SymIdx + uint32(r.NSym()+r.NHashed64def()+r.NHasheddef()), true
		}
		return 0, false
	}
	symbols := make([]*symbol, ndef)
	var read func(i uint32) *symbol
	read = func(i uint32) *symbol {
		if symbols[i] != nil {
			return symbols[i]
		}
		s := &symbol{name: nameOf(i), data: r.Data(i)}
		symbols[i] = s
		for _, rel := range r.Relocs(i) {
			to := reloc{off: int(rel.Off()), size: int(rel.Siz()), typ: objabi.RelocType(rel.Type()), add: rel.Add()}
			if j, ok := index(rel.Sym()); ok {
				to.name = nameOf(j)
				if j < ndef && (to.typ == objabi.R_DWARFSECREF || strings.HasPrefix(to.name, constants.TypeNameDataPrefix)) {
					to.to = read(j)
				}
			} else if sym := rel.Sym(); sym.PkgIdx == goobj.PkgIdxBuiltin {
				to.name = builtinName(int(sym.SymIdx), firstType)
			} else {
				to.name = refNames[sym]
			}
			s.relocs = append(s.relocs, to)
		}
		return s
	}
	for i := range ndef {
		sym := r.Sym(i)
		kind := objabi.SymKind(sym.Type())
		name := sym.Name(r)
		if !kind.IsText() {
			switch {
			case kind == objabi.SDWARFCUINFO && strings.HasPrefix(name, "go:cuinfo.producer."):
				u.producer = string(r.Data(i))
			case kind == objabi.SDWARFCUINFO && strings.HasPrefix(name, "go:cuinfo.packagename."):
				u.name = string(r.Data(i))
			case kind == objabi.SDWARFCONST:
				u.consts = read(i)
			case strings.HasPrefix(name, constants.TypePrefix) && !strings.HasPrefix(name, constants.TypeDoubleDotPrefix):
				o.types[name] = read(i)
			}
			for _, aux := range r.Auxs(i) {
				if j, ok := index(aux.Sym()); ok && j < ndef && aux.Type() == goobj.AuxDwarfInfo {
					u.vars = append(u.vars, read(j))
				}
			}
			continue
		}
		f := &function{unit: u}
		for _, aux := range r.Auxs(i) {
			j, ok := index(aux.Sym())
			if !ok || j >= ndef {
				continue
			}
			switch aux.Type() {
			case goobj.AuxFuncInfo:
				info := goobj.FuncInfo{}
				f.topFrame = info.ReadFuncFlag(r.Data(j))&abi.FuncFlagTopFrame != 0
			case goobj.AuxDwarfInfo:
				f.info = read(j)
			case goobj.AuxDwarfLoc:
				f.loc = read(j)
			case goobj.AuxDwarfRanges:
				f.ranges = read(j)
			case goobj.AuxDwarfLines:
				f.lines = read(j)
			case goobj.AuxPcsp:
				f.pcsp = r.Data(j)
			}
		}
		if f.info == nil || len(f.info.data) == 0 {
			continue // assembly
		}
		f.symbol = *read(i)
		u.funcs = append(u.funcs, f)
		o.funcs[f.name] = f
	}
}
