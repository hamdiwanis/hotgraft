package debuginfo

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// The parts of DWARF needed here (versions 4 and 5, 32-bit format).
const (
	tagCompileUnit     = 0x11
	tagPartialUnit     = 0x3c
	tagSubprogram      = 0x2e
	tagVariable        = 0x34
	tagConstant        = 0x27
	tagArrayType       = 0x01
	tagPointerType     = 0x0f
	tagStructType      = 0x13
	tagSubroutineType  = 0x15
	tagTypedef         = 0x16
	tagUnspecifiedType = 0x3b
	tagBaseType        = 0x24
	tagMember          = 0x0d
	tagSubrangeType    = 0x21
	tagFormalParameter = 0x05
	tagUnspecParams    = 0x18

	atLocation      = 0x02
	atName          = 0x03
	atByteSize      = 0x0b
	atStmtList      = 0x10
	atLowPC         = 0x11
	atHighPC        = 0x12
	atLanguage      = 0x13
	atCompDir       = 0x1b
	atConstValue    = 0x1c
	atProducer      = 0x25
	atCount         = 0x37
	atMemberLoc     = 0x38
	atDeclFile      = 0x3a
	atDeclLine      = 0x3b
	atEncoding      = 0x3e
	atExternal      = 0x3f
	atFrameBase     = 0x40
	atType          = 0x49
	atVariableParam = 0x4b
	atRanges        = 0x55
	atTrampoline    = 0x56
	atAddrBase      = 0x73
	atGoKind        = 0x2900
	atGoKey         = 0x2901
	atGoElem        = 0x2902
	atGoEmbedded    = 0x2903
	atGoRuntimeType = 0x2904
	atGoPackageName = 0x2905
	atHidden        = 0x3ffe // ours: what a hidden unit consists of

	formAddr      = 0x01
	formBlock2    = 0x03
	formBlock4    = 0x04
	formData2     = 0x05
	formData4     = 0x06
	formData8     = 0x07
	formString    = 0x08
	formBlock     = 0x09
	formBlock1    = 0x0a
	formData1     = 0x0b
	formFlag      = 0x0c
	formSdata     = 0x0d
	formStrp      = 0x0e
	formUdata     = 0x0f
	formRefAddr   = 0x10
	formSecOffset = 0x17
	formExprloc   = 0x18
	formPresent   = 0x19
	formAddrx     = 0x1b

	opAddr         = 0x03
	opCallFrameCFA = 0x9c
)

var le = binary.LittleEndian

var errDWARF = errors.New("unexpected DWARF")

func uleb(b []byte, v uint64) []byte {
	for v >= 0x80 {
		b = append(b, byte(v)|0x80)
		v >>= 7
	}
	return append(b, byte(v))
}

func sleb(b []byte, v int64) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v == 0 && c&0x40 == 0 || v == -1 && c&0x40 != 0 {
			return append(b, c)
		}
		b = append(b, c|0x80)
	}
}

// getUleb reads a ULEB128 number and returns its length, 0 if it is cut off.
func getUleb(b []byte) (v uint64, n int) {
	v, n = binary.Uvarint(b)
	return v, max(n, 0)
}

type attrForm struct{ at, form uint64 }

type abbrev struct {
	tag      uint64
	children bool
	attrs    []attrForm
}

// abbrevTable is an abbreviation table: how the entries are encoded.
type abbrevTable struct {
	data    []byte // without the 0 at its end
	entries map[uint64]abbrev
	next    uint64 // the first code not in use
}

func parseAbbrevs(b []byte) (*abbrevTable, error) {
	t := &abbrevTable{entries: map[uint64]abbrev{}, next: 1}
	p := 0
	num := func() uint64 {
		v, n := getUleb(b[min(p, len(b)):])
		if n == 0 {
			p = len(b) + 1
			return 0
		}
		p += n
		return v
	}
	for {
		start := p
		if p >= len(b) {
			return nil, errDWARF
		}
		code := num()
		if code == 0 {
			t.data = b[:start:start]
			return t, nil
		}
		a := abbrev{tag: num()}
		if p >= len(b) {
			return nil, errDWARF
		}
		a.children = b[p] != 0
		p++
		for {
			at, form := num(), num()
			if p > len(b) {
				return nil, errDWARF
			}
			if at == 0 && form == 0 {
				break
			}
			a.attrs = append(a.attrs, attrForm{at, form})
		}
		t.entries[code] = a
		t.next = max(t.next, code+1)
	}
}

// add adds an abbreviation and returns its code.
func (t *abbrevTable) add(a abbrev) uint64 {
	code := t.next
	t.next++
	t.entries[code] = a
	t.data = uleb(uleb(t.data, code), a.tag)
	if a.children {
		t.data = append(t.data, 1)
	} else {
		t.data = append(t.data, 0)
	}
	for _, f := range a.attrs {
		t.data = uleb(uleb(t.data, f.at), f.form)
	}
	t.data = append(t.data, 0, 0)
	return code
}

// bytes returns the table as it is in .debug_abbrev.
func (t *abbrevTable) bytes() []byte { return append(t.data[:len(t.data):len(t.data)], 0) }

// die is an entry of .debug_info.
type die struct {
	off, end int // of its attributes; children follow
	code     uint64
	abbrev
	vals []attrVal
}

// attrVal says where an attribute's value is.
type attrVal struct {
	attrForm
	off, end int
}

func (d *die) attr(at uint64) *attrVal {
	for i := range d.vals {
		if d.vals[i].at == at {
			return &d.vals[i]
		}
	}
	return nil
}

func (d *die) str(b []byte, at uint64) string {
	if v := d.attr(at); v != nil && v.form == formString {
		return string(b[v.off : v.end-1])
	}
	return ""
}

// num returns the value of an attribute that is a number or an offset.
func (v *attrVal) num(b []byte) uint64 {
	switch v.form {
	case formUdata, formAddrx:
		x, _ := getUleb(b[v.off:])
		return x
	}
	switch v.end - v.off {
	case 1:
		return uint64(b[v.off])
	case 2:
		return uint64(le.Uint16(b[v.off:]))
	case 4:
		return uint64(le.Uint32(b[v.off:]))
	case 8:
		return le.Uint64(b[v.off:])
	}
	return 0
}

// parseDIE reads the entry at off. An entry with code 0 ends a list.
func (t *abbrevTable) parseDIE(b []byte, off, ptrSize int) (*die, error) {
	bad := func() (*die, error) { return nil, fmt.Errorf("%w: .debug_info at %#x", errDWARF, off) }
	if off < 0 || off >= len(b) {
		return bad()
	}
	d := &die{off: off}
	code, n := getUleb(b[off:])
	if n == 0 {
		return bad()
	}
	p := off + n
	d.code, d.end = code, p
	if code == 0 {
		return d, nil
	}
	a, ok := t.entries[code]
	if !ok {
		return bad()
	}
	d.abbrev = a
	d.vals = make([]attrVal, 0, len(a.attrs))
	for _, f := range a.attrs {
		if p > len(b) {
			return bad()
		}
		start, size := p, 0
		switch f.form {
		case formAddr:
			size = ptrSize
		case formData1, formFlag:
			size = 1
		case formData2:
			size = 2
		case formData4, formRefAddr, formSecOffset, formStrp:
			size = 4
		case formData8:
			size = 8
		case formPresent:
		case formString:
			for p < len(b) && b[p] != 0 {
				p++
			}
			size = 1
		case formUdata, formSdata, formAddrx:
			for p < len(b) && b[p] >= 0x80 {
				p++
			}
			size = 1
		case formBlock1:
			if p < len(b) {
				size = 1 + int(b[p])
			}
		case formBlock2:
			if p+2 <= len(b) {
				size = 2 + int(le.Uint16(b[p:]))
			}
		case formBlock4:
			if p+4 <= len(b) {
				size = 4 + int(le.Uint32(b[p:]))
			}
		case formBlock, formExprloc:
			v, n := getUleb(b[p:])
			if n == 0 || v > uint64(len(b)) {
				return bad()
			}
			size = n + int(v)
		default:
			return nil, fmt.Errorf("%w: form %#x", errDWARF, f.form)
		}
		p += size
		if p > len(b) {
			return bad()
		}
		d.vals = append(d.vals, attrVal{f, start, p})
	}
	d.end = p
	return d, nil
}

// skip returns the offset behind d and its children. visit, if it is not nil,
// is called for each of them, d included.
func (t *abbrevTable) skip(b []byte, d *die, ptrSize int, visit func(*die) error) (int, error) {
	depth := 0
	for {
		if visit != nil && d.code != 0 {
			if err := visit(d); err != nil {
				return 0, err
			}
		}
		switch {
		case d.code == 0:
			depth--
		case d.children:
			depth++
		}
		if depth <= 0 {
			return d.end, nil
		}
		var err error
		if d, err = t.parseDIE(b, d.end, ptrSize); err != nil {
			return 0, err
		}
	}
}

// unitHeader is the start of a unit in .debug_info.
type unitHeader struct {
	off, end  int // of the unit
	version   int
	abbrevs   int // offset of its table
	abbrevPos int // where that offset is
	die       int // offset of its first entry
}

func parseUnits(b []byte) ([]unitHeader, error) {
	var units []unitHeader
	for off := 0; off < len(b); {
		if len(b)-off < 12 {
			return nil, errDWARF
		}
		n := le.Uint32(b[off:])
		if n >= 0xfffffff0 || int(n) > len(b)-off-4 {
			return nil, fmt.Errorf("%w: 64-bit format, or .debug_info is cut off", errDWARF)
		}
		u := unitHeader{off: off, end: off + 4 + int(n), version: int(le.Uint16(b[off+4:]))}
		switch u.version {
		case 2, 3, 4:
			u.abbrevPos, u.die = off+6, off+11
		case 5:
			u.abbrevPos, u.die = off+8, off+12
			if b[off+6] != 1 { // DW_UT_compile
				u.die = u.end
			}
		default:
			return nil, fmt.Errorf("%w: version %d", errDWARF, u.version)
		}
		u.abbrevs = int(le.Uint32(b[u.abbrevPos:]))
		units = append(units, u)
		off = u.end
	}
	return units, nil
}
