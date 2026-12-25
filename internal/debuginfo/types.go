package debuginfo

import (
	"reflect"
	"strings"
)

// typeCopier writes the types that an image refers to. The linker makes the
// entries of types from their descriptors. Those the program has are copied
// from there; new ones are made in the same way.
type typeCopier struct {
	im *image
	// descriptors returns the type descriptor "type:NAME", or nil.
	descriptors func(name string) *symbol
	// module, if it is not nil, is the loaded module that the image is about:
	// from a type's address, a debugger finds the entry of the type with
	// what it is relative to the module's types.
	module *moduleTypes

	fixups []typeRef
	at     map[string]uint32 // where new types are, by name
	copied map[uint32]uint32 // where the program's types at these offsets are now
	codes  map[string]uint64 // of our abbreviations
	make   map[string]func(name string)
}

type moduleTypes struct {
	base uint64            // the module's runtime.moduledata.types
	at   map[string]uint64 // the types in the module, by name
}

// typeRef is a place in .debug_info that refers to a type: by name, or to the
// one at the offset off in the program.
type typeRef struct {
	pos  int
	off  uint32
	name string
}

func newTypeCopier(im *image, descriptors func(string) *symbol) *typeCopier {
	return &typeCopier{im: im, descriptors: descriptors, at: map[string]uint32{}, copied: map[uint32]uint32{},
		codes: map[string]uint64{}, make: map[string]func(string){}}
}

// use makes the four bytes at pos in .debug_info a reference to a type.
func (t *typeCopier) use(name string, pos int) {
	if off, ok := t.im.x.types[name]; ok {
		t.fixups = append(t.fixups, typeRef{pos: pos, off: off})
	} else {
		t.fixups = append(t.fixups, typeRef{pos: pos, name: name})
	}
}

// place adds a unit with all types in use.
func (t *typeCopier) place() error {
	if len(t.fixups) == 0 && t.module == nil {
		return nil
	}
	start := t.im.beginUnit(t.im.typesAbbrev, "hotgraft/types")
	if t.module != nil {
		// A value in an interface can have any of them.
		for _, name := range sortedKeys(t.module.at) {
			if _, ok := t.im.x.types[name]; !ok && t.at[name] == 0 {
				t.create(name)
			}
		}
	}
	for i := 0; i < len(t.fixups); i++ { // it grows meanwhile
		ref := t.fixups[i]
		var at uint32
		if ref.name != "" {
			if t.at[ref.name] == 0 {
				t.create(ref.name)
			}
			at = t.at[ref.name]
		} else {
			if t.copied[ref.off] == 0 {
				t.copied[ref.off] = uint32(len(t.im.info))
				if err := t.copy(ref.off, nil); err != nil {
					return err
				}
			}
			at = t.copied[ref.off]
		}
		le.PutUint32(t.im.info[ref.pos:], at)
	}
	t.im.endUnit(start)
	return nil
}

// copy appends the entry at off in the program, with its children. subst has
// other types for fields, by the field's name.
func (t *typeCopier) copy(off uint32, subst map[string]string) error {
	x := t.im.x
	info := x.secs["debug_info"]
	d, err := x.abbrevs.parseDIE(info, int(off), x.ptrSize)
	if err != nil {
		return err
	}
	base := len(t.im.info)
	end, err := x.abbrevs.skip(info, d, x.ptrSize, func(d *die) error {
		to := subst[d.str(info, atName)]
		for _, v := range d.vals {
			if v.form != formRefAddr {
				continue
			}
			pos := base + v.off - int(off)
			if v.at == atType && to != "" {
				t.use(to, pos)
				continue
			}
			ref := le.Uint32(info[v.off:])
			if !x.typesOff[ref] {
				return errDWARF
			}
			t.fixups = append(t.fixups, typeRef{pos: pos, off: ref})
		}
		return nil
	})
	if err != nil {
		return err
	}
	t.im.info = append(t.im.info, info[off:end]...)
	if v := d.attr(atGoRuntimeType); v != nil && t.module != nil {
		// It is relative to the program's types there, here to the module's.
		at := t.im.info[base+v.off-int(off):]
		if n := le.Uint64(at); n != 0 {
			le.PutUint64(at, n+x.syms["runtime.types"].Value-t.module.base)
		}
	}
	return nil
}

// children copies the fields of a struct type of the runtime.
func (t *typeCopier) children(name string, subst map[string]string) error {
	x := t.im.x
	info := x.secs["debug_info"]
	d := t.structOf(name)
	if d == nil {
		return nil // a debugger shows no fields then
	}
	for off := d.end; ; {
		c, err := x.abbrevs.parseDIE(info, off, x.ptrSize)
		if err != nil || c.code == 0 {
			return err
		}
		if err := t.copy(uint32(off), subst); err != nil {
			return err
		}
		if off, err = x.abbrevs.skip(info, c, x.ptrSize, nil); err != nil {
			return err
		}
	}
}

// structOf returns the entry of a struct type of the program, not the typedef
// of the same name that refers to it.
func (t *typeCopier) structOf(name string) *die {
	x := t.im.x
	info := x.secs["debug_info"]
	off, ok := x.types[name]
	for range 2 {
		if !ok {
			break
		}
		d, err := x.abbrevs.parseDIE(info, int(off), x.ptrSize)
		if err != nil {
			break
		}
		if d.tag == tagStructType && d.children {
			return d
		}
		v := d.attr(atType)
		if v == nil {
			break
		}
		off = le.Uint32(info[v.off:])
	}
	return nil
}

func (t *typeCopier) sizeOf(name string) uint64 {
	if d := t.structOf(name); d != nil {
		if v := d.attr(atByteSize); v != nil {
			return v.num(t.im.x.secs["debug_info"])
		}
	}
	return 0
}

// value is an attribute of a new entry: a string, a number or, for
// formRefAddr, the name of a type.
type value struct {
	at, form uint64
	str      string
	num      uint64
}

func ref(at uint64, name string) value { return value{at: at, form: formRefAddr, str: name} }

func (t *typeCopier) entry(tag uint64, children bool, vals ...value) {
	a := abbrev{tag: tag, children: children}
	key := []byte{byte(tag), 0}
	if children {
		key[1] = 1
	}
	for _, v := range vals {
		a.attrs = append(a.attrs, attrForm{v.at, v.form})
		key = uleb(uleb(key, v.at), v.form)
	}
	code, ok := t.codes[string(key)]
	if !ok {
		code = t.im.abbrevs.add(a)
		t.codes[string(key)] = code
	}
	b := uleb(t.im.info, code)
	for _, v := range vals {
		switch v.form {
		case formString:
			b = append(append(b, v.str...), 0)
		case formUdata:
			b = uleb(b, v.num)
		case formData1, formFlag:
			b = append(b, byte(v.num))
		case formAddr:
			b = le.AppendUint64(b, v.num)
		case formRefAddr:
			t.use(v.str, len(b))
			b = le.AppendUint32(b, 0)
		}
	}
	t.im.info = b
}

func (t *typeCopier) end() { t.im.info = append(t.im.info, 0) }

// create adds the new type name.
func (t *typeCopier) create(name string) {
	t.at[name] = uint32(len(t.im.info))
	if f := t.make[name]; f != nil {
		f(name)
		return
	}
	named := value{at: atName, form: formString, str: name}
	desc := t.descriptors("type:" + name)
	if desc == nil || len(desc.data) < 48 {
		if elem, ok := strings.CutPrefix(name, "*"); ok {
			t.entry(tagPointerType, false, named, ref(atType, elem))
			return
		}
		// Unknown: a debugger shows no value then.
		t.entry(tagUnspecifiedType, false, named)
		return
	}
	kind := reflect.Kind(desc.data[23] & 31)
	vals := []value{named, {at: atGoKind, form: formData1, num: uint64(kind)}}
	if t.module != nil {
		if addr, ok := t.module.at[name]; ok {
			vals = append(vals, value{at: atGoRuntimeType, form: formAddr, num: addr - t.module.base})
		}
	}
	word := func(off int) uint64 {
		if off+8 > len(desc.data) {
			return 0
		}
		return le.Uint64(desc.data[off:])
	}
	size := value{at: atByteSize, form: formUdata, num: word(0)}
	// to returns the name of the type that the word at off points to.
	to := func(off int) string {
		if r := desc.reloc(off); r != nil {
			return strings.TrimPrefix(r.name, "type:")
		}
		return "?"
	}
	uncommon := 0
	if desc.data[20]&1 != 0 { // abi.TFlagUncommon
		uncommon = 16
	}
	base := func(encoding uint64) {
		size.form = formData1
		t.entry(tagBaseType, false, append(vals, value{at: atEncoding, form: formData1, num: encoding}, size)...)
	}
	// define adds a typedef after the type's definition f, unless it has no
	// name of its own.
	define := func(f func()) {
		f()
		if strings.HasPrefix(name, "map[") || strings.HasPrefix(name, "struct {") || strings.HasPrefix(name, "noalg.struct {") ||
			strings.HasPrefix(name, "chan ") || name[0] == '[' || name[0] == '*' {
			return
		}
		def := "definition of " + name
		t.at[def], t.at[name] = t.at[name], uint32(len(t.im.info))
		t.entry(tagTypedef, false, named, ref(atType, def))
	}
	switch kind {
	case reflect.Bool:
		base(2) // DW_ATE_boolean
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		base(5) // DW_ATE_signed
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		base(7) // DW_ATE_unsigned
	case reflect.Float32, reflect.Float64:
		base(4) // DW_ATE_float
	case reflect.Complex64, reflect.Complex128:
		base(3) // DW_ATE_complex_float
	case reflect.UnsafePointer:
		t.entry(tagPointerType, false, vals...)
	case reflect.Pointer:
		define(func() { t.entry(tagPointerType, false, append(vals, ref(atType, to(48)))...) })
	case reflect.Array:
		define(func() {
			t.entry(tagArrayType, true, append(vals, size, ref(atType, to(48)))...)
			t.entry(tagSubrangeType, false, ref(atType, "uintptr"), value{at: atCount, form: formUdata, num: word(64)})
			t.end()
		})
	case reflect.String:
		t.like(name, "runtime.stringStructDWARF", append(vals, size), nil)
	case reflect.Slice:
		define(func() {
			t.like(name, "runtime.slice", append(vals, size, ref(atGoElem, to(48))), map[string]string{"array": "*" + to(48)})
		})
	case reflect.Interface:
		def := "runtime.iface"
		if word(64) == 0 {
			def = "runtime.eface"
		}
		define(func() { t.entry(tagTypedef, false, append(vals, ref(atType, def))...) })
	case reflect.Func:
		in, out := int(le.Uint16(desc.data[48:])), int(le.Uint16(desc.data[50:]))
		variadic := out&(1<<15) != 0
		out &= 1<<15 - 1
		define(func() {
			t.entry(tagSubroutineType, true, append(vals, size)...)
			for i := range in {
				t.entry(tagFormalParameter, false, ref(atType, to(56+uncommon+8*i)))
			}
			if variadic {
				t.entry(tagUnspecParams, false)
			}
			for i := range out {
				t.entry(tagFormalParameter, false, value{at: atVariableParam, form: formFlag, num: 1}, ref(atType, to(56+uncommon+8*(in+i))))
			}
			t.end()
		})
	case reflect.Struct:
		define(func() {
			t.entry(tagStructType, true, append(vals, size)...)
			for i := range int(word(64)) {
				off := 80 + uncommon + 24*i
				field, embedded := "", uint64(0)
				if r := desc.reloc(off); r != nil && r.to != nil {
					field, embedded = fieldName(r.to.data)
				}
				t.entry(tagMember, false, value{at: atName, form: formString, str: field}, value{at: atMemberLoc, form: formUdata, num: word(off + 16)},
					ref(atType, to(off+8)), value{at: atGoEmbedded, form: formFlag, num: embedded})
			}
			t.end()
		})
	case reflect.Map:
		t.entry(tagTypedef, false, append(vals, ref(atGoKey, to(48)), ref(atGoElem, to(56)), ref(atType, t.mapType(to(48), to(56), to(64))))...)
	case reflect.Chan:
		t.entry(tagTypedef, false, append(vals, ref(atGoElem, to(48)), ref(atType, t.chanType(to(48))))...)
	default:
		t.entry(tagUnspecifiedType, false, named)
	}
}

// fieldName decodes an internal/abi.Name.
func fieldName(b []byte) (name string, embedded uint64) {
	if len(b) < 2 {
		return "", 0
	}
	n, k := getUleb(b[1:])
	if k == 0 || n > uint64(len(b)-1-k) {
		return "", 0
	}
	return string(b[1+k : 1+k+int(n)]), uint64(b[0]>>3) & 1
}

// like adds a struct type with the fields of the runtime's type proto.
func (t *typeCopier) like(name, proto string, vals []value, subst map[string]string) {
	start := len(t.im.info)
	t.entry(tagStructType, true, vals...)
	if err := t.children(proto, subst); err != nil {
		t.im.info = t.im.info[:start]
		t.entry(tagUnspecifiedType, false, value{at: atName, form: formString, str: name})
		return
	}
	t.end()
}

// variant returns the name of a struct type like proto, except for the types
// of some fields.
func (t *typeCopier) variant(name, proto string, subst map[string]string) string {
	t.make[name] = func(string) {
		t.like(name, proto, []value{{at: atName, form: formString, str: name}, {at: atByteSize, form: formUdata, num: t.sizeOf(proto)},
			{at: atGoKind, form: formData1, num: uint64(reflect.Struct)}}, subst)
	}
	return name
}

// mapType returns the name of what a map[k]v is a pointer to.
func (t *typeCopier) mapType(k, v, group string) string {
	args := "<" + k + "," + v + ">"
	groups := t.variant("groupReference"+args, "internal/runtime/maps.groupsReference", map[string]string{"data": "*" + group})
	table := t.variant("table"+args, "internal/runtime/maps.table", map[string]string{"groups": groups})
	return "*" + t.variant("map"+args, "internal/runtime/maps.Map", map[string]string{"dirPtr": "**" + table})
}

// chanType returns the name of what a chan elem is a pointer to.
func (t *typeCopier) chanType(elem string) string {
	waiting := "waitingG" // from Go 1.28
	if t.structOf("runtime."+waiting) == nil {
		waiting = "sudog"
	}
	g := t.variant(waiting+"<"+elem+">", "runtime."+waiting, map[string]string{"elem": "*" + elem})
	q := t.variant("waitq<"+elem+">", "runtime.waitq", map[string]string{"first": "*" + g, "last": "*" + g})
	return "*" + t.variant("hchan<"+elem+">", "runtime.hchan", map[string]string{"recvq": q, "sendq": q})
}

// reloc returns what goes into the word at off.
func (s *symbol) reloc(off int) *reloc {
	for i := range s.relocs {
		if s.relocs[i].off == off && s.relocs[i].size == 8 {
			return &s.relocs[i]
		}
	}
	return nil
}
