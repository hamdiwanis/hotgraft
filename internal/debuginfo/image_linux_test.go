package debuginfo

import (
	"cmp"
	"debug/dwarf"
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/goobj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/toolchain/objabi"
)

// goBin is $GO, or the go command of the toolchain these tests run with. hgo
// can be built with another one than the program, so they can differ.
var goBin = cmp.Or(os.Getenv("GO"), filepath.Join(runtime.GOROOT(), "bin", "go"))

// app is a program built as hgo run -debug does, and the objects of its own
// packages compiled as for a patch.
type app struct {
	dir, exe string
	dynamic  string // for Split, see buildApp
	builder  *build.Builder
	own      map[string]string // import paths, by directory
	objects  map[string]*Object
}

// variant is a way to build the program.
type variant struct {
	flags string   // for the compiler, in addition
	env   []string // for goobj and the compiler
}

// variants runs a test with the DWARF version that the compiler writes, and
// with the one before; and with optimized code, which has location lists.
func variants(t *testing.T, f func(t *testing.T, v variant)) {
	old := []string{"GOEXPERIMENT=nodwarf5"}
	t.Run("default", func(t *testing.T) { f(t, variant{"-N ", nil}) })
	t.Run("nodwarf5", func(t *testing.T) { f(t, variant{"-N ", old}) })
	t.Run("optimized", func(t *testing.T) { f(t, variant{"", nil}) })
	t.Run("optimized,nodwarf5", func(t *testing.T) { f(t, variant{"", old}) })
}

// buildApp builds a copy of testdata/app.
func buildApp(t *testing.T, v variant) *app {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/app")); err != nil {
		t.Fatal(err)
	}
	for _, e := range v.env {
		k, v, _ := strings.Cut(e, "=")
		t.Setenv(k, v)
	}
	a := &app{dir: dir, exe: filepath.Join(t.TempDir(), "app"), dynamic: "main.dynamic",
		builder: &build.Builder{Go: goBin, GCFlags: v.flags + build.DevGCFlags}, objects: map[string]*Object{}}
	a.build(t, a.exe)
	var err error
	if a.own, err = a.builder.Load(dir); err != nil {
		t.Fatal(err)
	}
	for d := range a.own {
		a.compile(t, d)
	}
	return a
}

// build builds the program as it is now.
func (a *app) build(t *testing.T, exe string) {
	t.Helper()
	c := exec.Command(goBin, "build", "-gcflags=all="+a.builder.GCFlags, "-ldflags=-checklinkname=0 -compressdwarf=false", "-o", exe, ".")
	c.Dir = a.dir
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func (a *app) compile(t *testing.T, dir string) *build.Result {
	t.Helper()
	res, err := a.builder.Compile(t.Context(), dir, t.TempDir(), nil, 1)
	if err != nil {
		t.Fatal(err)
	}
	o, err := ReadObject(res.Object, res.PkgPath)
	if err != nil {
		t.Fatal(err)
	}
	a.objects[res.PkgPath] = o
	return res
}

// TestSameAsLinker makes an image of the program's packages at the addresses
// that the linker gave them. It has to say what the linker's own debug
// information says.
func TestSameAsLinker(t *testing.T) {
	variants(t, testSameAsLinker)
	for _, arch := range []string{"amd64", "arm64"} {
		if arch != runtime.GOARCH {
			t.Run(arch, func(t *testing.T) {
				testSameAsLinker(t, variant{"-N ", []string{"GOARCH=" + arch, "CGO_ENABLED=0"}})
			})
		}
	}
}

func testSameAsLinker(t *testing.T, v variant) {
	a := buildApp(t, v)
	x, err := OpenExe(a.exe)
	if err != nil {
		t.Fatal(err)
	}
	defer x.Close()
	want := 5
	if slices.Contains(v.env, "GOEXPERIMENT=nodwarf5") {
		want = 4
	}
	if x.version != want {
		t.Fatalf("the program has DWARF version %d, want %d", x.version, want)
	}
	linked := readInfo(t, nil, a.exe)
	lists := 0
	for _, f := range linked.funcs {
		lists += strings.Count(strings.Join(f.says, "\n"), " in [")
	}
	if lists < 10 {
		t.Errorf("only %d location lists", lists)
	}
	compareWithLinker(t, a, x, linked)
	// Once more as if the program had none of the types that the packages'
	// objects have.
	made := 0
	for _, o := range a.objects {
		for name := range o.types {
			name = strings.TrimPrefix(name, "type:")
			if x.types[name] != 0 {
				delete(x.types, name)
				made++
			}
		}
	}
	if made < 40 {
		t.Errorf("only %d types to make", made)
	}
	compareWithLinker(t, a, x, linked)
}

func compareWithLinker(t *testing.T, a *app, x *Exe, want *info) {
	t.Helper()
	im := newImage(x, func(name string) (uint64, bool) {
		s, ok := x.syms[name]
		return s.Value, ok
	}, func(name string) *symbol {
		for _, o := range a.objects {
			if s := o.types[name]; s != nil {
				return s
			}
		}
		return nil
	})
	n := 0
	for _, u := range x.units {
		o := a.objects[u.pkg]
		if o == nil {
			continue
		}
		var funcs []*placed
		for _, fn := range u.funcs {
			addr := fn.addr
			f := o.funcs[x.funcAt[addr]]
			if f == nil {
				t.Errorf("the object has no %s", x.funcAt[addr])
				continue
			}
			if f.name == u.pkg+".init" {
				continue // compiled with another setting
			}
			funcs = append(funcs, &placed{function: f, at: addr, first: addr})
			im.frame = appendFrame(im.frame, x.machine, addr, uint64(len(f.data)), f.pcsp, f.topFrame)
			n++
		}
		if err := im.addUnit(o.units[0], funcs, true); err != nil {
			t.Fatal(err)
		}
	}
	if n < 20 {
		t.Fatalf("only %d functions", n)
	}
	file := filepath.Join(t.TempDir(), "image")
	if err := im.write(file); err != nil {
		t.Fatal(err)
	}
	got := readInfo(t, nil, file)
	for _, name := range slices.Sorted(maps.Keys(got.funcs)) {
		if err := got.funcs[name].same(want.funcs[name]); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if got.funcs[name].low != want.funcs[name].low {
			t.Errorf("%s is at %#x, want %#x", name, got.funcs[name].low, want.funcs[name].low)
		}
	}
	if len(got.funcs) != n {
		t.Errorf("%d functions in the image, want %d", len(got.funcs), n)
	}
	for _, name := range []string{"main.total", "main.orders", "main.queue", "main.hooks", "const main.limit", "const main.busy", "const example.com/app/shop.Tax"} {
		if got.vars[name] == "" || got.vars[name] != want.vars[name] {
			t.Errorf("%s:\n got %s\nwant %s", name, got.vars[name], want.vars[name])
		}
	}
	compareFrames(t, a.exe, file, x)
}

// info is what debug information says about the program's own packages, in a
// form that can be compared.
type info struct {
	all   []*funcInfo
	funcs map[string]*funcInfo // the last of each name
	vars  map[string]string
}

// funcInfo is what is said about a function. Its addresses are relative to at.
type funcInfo struct {
	name       string
	low, high  uint64
	at         uint64 // low, or if the function takes over from another entry, where the code starts
	trampoline uint64
	says       []string
}

func (f *funcInfo) same(want *funcInfo) error {
	if want == nil {
		return errors.New("not in the linker's debug information")
	}
	return same(want.says, f.says)
}

// find returns the function that Delve finds at pc: of all that end after it,
// the one that starts first.
func (in *info) find(pc uint64) (f *funcInfo) {
	for _, g := range in.all {
		if pc < g.high && (f == nil || g.low < f.low) {
			f = g
		}
	}
	if f == nil || pc < f.low {
		return nil
	}
	return f
}

// unitInfo is a unit in one of the files that are read together.
type unitInfo struct {
	ranges [][2]uint64
	lists  func(off int64) string // the location list there
}

// readInfo reads files that a debugger has at the same time, in its order. at
// has the addresses where functions start, if entries can start before them.
func readInfo(t *testing.T, at map[uint64]bool, files ...string) *info {
	t.Helper()
	in := &info{funcs: map[string]*funcInfo{}, vars: map[string]string{}}
	var units []unitInfo
	for _, file := range files {
		units = in.read(t, at, file, units)
	}
	return in
}

func (in *info) read(t *testing.T, at map[uint64]bool, file string, units []unitInfo) []unitInfo {
	t.Helper()
	f, err := elf.Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	d, err := f.DWARF()
	if err != nil {
		t.Fatal(err)
	}
	section := func(name string) []byte {
		s := f.Section(name)
		if s == nil {
			return nil
		}
		b, err := s.Data()
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	loc, loclists, addrs := section(".debug_loc"), section(".debug_loclists"), section(".debug_addr")
	types := map[dwarf.Offset]string{}
	typeOf := func(e *dwarf.Entry) string {
		off, ok := e.Val(dwarf.AttrType).(dwarf.Offset)
		if !ok {
			return ""
		}
		s, ok := types[off]
		if !ok {
			typ, err := d.Type(off)
			if err != nil {
				t.Fatalf("%s: type of %v: %v", file, e, err)
			}
			s = describe(typ, 5)
			types[off] = s
		}
		return s
	}
	r := d.Reader()
	for {
		cu, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		if cu == nil {
			return units
		}
		name, _ := cu.Val(dwarf.AttrName).(string)
		old := name == "hotgraft/replaced"
		if cu.Tag != dwarf.TagCompileUnit || name != "main" && !strings.HasPrefix(name, "example.com/") && !old {
			r.SkipChildren()
			continue
		}
		var files []*dwarf.LineFile
		var lines []dwarf.LineEntry
		if lr, err := d.LineReader(cu); err != nil {
			t.Fatal(err)
		} else {
			files = lr.Files()
			for {
				var e dwarf.LineEntry
				if err := lr.Next(&e); errors.Is(err, io.EOF) {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				lines = append(lines, e)
			}
		}
		addrBase, _ := cu.Val(dwarf.AttrAddrBase).(int64)
		unit := unitInfo{lists: func(off int64) string {
			if loclists != nil {
				return locations5(loclists[off:], addrs[addrBase:])
			}
			return locations4(loc[off:])
		}}
		if unit.ranges, err = d.Ranges(cu); err != nil {
			t.Fatal(err)
		}
		units = append(units, unit)
		var fn *funcInfo
		depth := 0
		for {
			e, err := r.Next()
			if err != nil {
				t.Fatal(err)
			}
			if e.Tag == 0 {
				if depth--; depth < 0 {
					break
				}
				continue
			}
			n, _ := e.Val(dwarf.AttrName).(string)
			switch {
			case depth == 0 && e.Tag == dwarf.TagSubprogram:
				fn = &funcInfo{name: strings.TrimSuffix(n, "\u200b"), low: e.Val(dwarf.AttrLowpc).(uint64)}
				size, ok := e.Val(dwarf.AttrHighpc).(int64)
				if !ok {
					size = int64(e.Val(dwarf.AttrHighpc).(uint64) - fn.low)
				}
				fn.high = fn.low + uint64(size)
				fn.trampoline, _ = e.Val(dwarf.AttrTrampoline).(uint64)
				for fn.at = fn.low; at != nil && !at[fn.at]; fn.at++ {
					if fn.at == fn.high {
						t.Fatalf("%s: %s is not where a function is", file, n)
					}
				}
				if (fn.at != fn.low) != strings.HasSuffix(n, "\u200b") && !old {
					t.Errorf("%s: %q starts at %#x, and its code at %#x", file, n, fn.low, fn.at)
				}
				in.all = append(in.all, fn)
				in.funcs[fn.name] = fn
				fn.says = append(fn.says, fmt.Sprintf("%d bytes", fn.high-fn.at))
				if !old && !slices.ContainsFunc(unit.ranges, func(r [2]uint64) bool { return r[0] <= fn.at && fn.high <= r[1] }) {
					t.Errorf("%s: %s is not in the ranges of its unit", file, n)
				}
				entry := false
				for i, l := range lines {
					if l.EndSequence && l.Address <= fn.low {
						continue // of the function before it
					}
					if l.Address >= fn.low && l.Address < fn.at {
						// Delve looks there for the line that the entry is on.
						if l.IsStmt || i+1 == len(lines) || lines[i+1].File != l.File || lines[i+1].Line != l.Line {
							t.Errorf("%s: %s: %+v comes before %+v", file, n, l, lines[i+1])
						}
						entry = true
						continue
					}
					if l.Address >= fn.low && l.Address < fn.high || l.EndSequence && l.Address == fn.high {
						s := fmt.Sprintf("%#x stmt=%v prologue=%v end=%v", l.Address-fn.at, l.IsStmt, l.PrologueEnd, l.EndSequence)
						if !l.EndSequence {
							s += fmt.Sprintf(" %s:%d", l.File.Name, l.Line)
						}
						fn.says = append(fn.says, s)
					}
				}
				if fn.low != fn.at && !old && !entry {
					t.Errorf("%s: %s has no line for its entry", file, n)
				}
			case depth == 0 && e.Tag == dwarf.TagVariable:
				in.vars[n] = fmt.Sprintf("%x %s", e.Val(dwarf.AttrLocation), typeOf(e))
			case depth == 0 && e.Tag == dwarf.TagConstant:
				in.vars["const "+n] = fmt.Sprintf("%v %s", e.Val(dwarf.AttrConstValue), typeOf(e))
			case depth > 0 && fn != nil:
				s := fmt.Sprintf("%*s%v %s line=%v type=%s", depth, "", e.Tag, n, e.Val(dwarf.AttrDeclLine), typeOf(e))
				if i, ok := e.Val(dwarf.AttrDeclFile).(int64); ok && int(i) < len(files) && files[i] != nil {
					s += " file=" + files[i].Name
				}
				switch v := e.Val(dwarf.AttrLocation).(type) {
				case []byte:
					s += fmt.Sprintf(" at %x", v)
				case int64:
					// Delve looks in the first unit that covers the function,
					// whichever file has the variable.
					i := slices.IndexFunc(units, func(u unitInfo) bool {
						return slices.ContainsFunc(u.ranges, func(r [2]uint64) bool { return r[0] <= fn.at && fn.at < r[1] })
					})
					s += " in " + relative(units[i].lists(v), fn.at)
				}
				rs, err := d.Ranges(e)
				if err != nil {
					t.Errorf("%s: %s: ranges of %v: %v", file, n, e, err)
				}
				for _, r := range rs {
					s += fmt.Sprintf(" range %#x-%#x", r[0]-fn.at, r[1]-fn.at)
				}
				fn.says = append(fn.says, s)
			}
			if e.Children {
				depth++
			}
		}
	}
}

// listed is an address range in what locations4 and locations5 return.
var listed = regexp.MustCompile(`\[(\w+),(\w+)\)`)

func relative(list string, at uint64) string {
	return listed.ReplaceAllStringFunc(list, func(s string) string {
		var from, to uint64
		_, _ = fmt.Sscanf(s, "[%v,%v)", &from, &to)
		return fmt.Sprintf("[%#x,%#x)", from-at, to-at)
	})
}

// describe describes a type with the types in it, to some depth.
func describe(typ dwarf.Type, depth int) string {
	name := typ.Common().Name
	if name == "" {
		name = typ.String()
	}
	s := fmt.Sprintf("%T %s %d", typ, name, typ.Size())
	if depth == 0 {
		return s
	}
	switch typ := typ.(type) {
	case *dwarf.TypedefType:
		s += " = " + describe(typ.Type, depth-1)
	case *dwarf.PtrType:
		s += " to " + describe(typ.Type, depth-1)
	case *dwarf.ArrayType:
		s += fmt.Sprintf(" [%d] ", typ.Count) + describe(typ.Type, depth-1)
	case *dwarf.StructType:
		s += " {"
		for _, f := range typ.Field {
			s += fmt.Sprintf("%s@%d %s; ", f.Name, f.ByteOffset, describe(f.Type, depth-1))
		}
		s += "}"
	case *dwarf.FuncType:
		s += " ("
		for _, p := range typ.ParamType {
			s += describe(p, depth-1) + ", "
		}
		s += ")"
	}
	return s
}

func locations4(b []byte) (s string) {
	base := uint64(0)
	for {
		from, to := le.Uint64(b), le.Uint64(b[8:])
		b = b[16:]
		switch {
		case from == 0 && to == 0:
			return s
		case from == ^uint64(0):
			base = to
		default:
			n := le.Uint16(b)
			s += fmt.Sprintf("[%#x,%#x) %x ", base+from, base+to, b[2:2+n])
			b = b[2+n:]
		}
	}
}

func locations5(b, addrs []byte) (s string) {
	num := func() uint64 {
		v, n := getUleb(b)
		b = b[n:]
		return v
	}
	base := uint64(0)
	for {
		kind := b[0]
		b = b[1:]
		switch kind {
		case 0: // DW_LLE_end_of_list
			return s
		case 1: // DW_LLE_base_addressx
			base = le.Uint64(addrs[8*num():])
		case 4: // DW_LLE_offset_pair
			from, to, n := num(), num(), num()
			s += fmt.Sprintf("[%#x,%#x) %x ", base+from, base+to, b[:n])
			b = b[n:]
		default:
			return s + fmt.Sprintf("kind %d", kind)
		}
	}
}

func same(want, got []string) error {
	if reflect.DeepEqual(want, got) {
		return nil
	}
	for i := range max(len(want), len(got)) {
		var w, g string
		if i < len(want) {
			w = want[i]
		}
		if i < len(got) {
			g = got[i]
		}
		if w != g {
			return fmt.Errorf("difference %d of %d:\n got %s\nwant %s", i, len(want), g, w)
		}
	}
	return nil
}

// compareFrames compares the entries of .debug_frame in the image with those
// of the program.
func compareFrames(t *testing.T, exe, image string, x *Exe) {
	t.Helper()
	read := func(file string) (string, map[uint64]string) {
		f, err := elf.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		b, err := f.Section(".debug_frame").Data()
		if err != nil {
			t.Fatal(err)
		}
		var header string
		entries := map[uint64]string{}
		for len(b) > 0 {
			n := int(le.Uint32(b)) + 4
			if le.Uint32(b[4:]) == 0xffffffff {
				header = string(b[:n])
			} else {
				entries[le.Uint64(b[8:])] = string(b[:n])
			}
			b = b[n:]
		}
		return header, entries
	}
	wantHead, want := read(exe)
	head, got := read(image)
	if head != wantHead {
		t.Errorf("the header of .debug_frame is %x, want %x", head, wantHead)
	}
	if len(got) < 20 {
		t.Errorf("only %d entries in .debug_frame", len(got))
	}
	for addr, b := range got {
		if want[addr] != b {
			t.Errorf("frame of %s:\n got %x\nwant %x", x.funcAt[addr], b, want[addr])
		}
	}
}

// TestReleases checks what is known about each release of Go with the release
// that built this test. For a new one, look at the lists in go/src.
func TestReleases(t *testing.T) {
	release := goRelease.FindString(runtime.Version())
	first, ok := firstBuiltinType[release]
	if !ok {
		t.Fatalf("no entry for %s in firstBuiltinType", release)
	}
	for i := range goobj.NBuiltin() {
		want, _ := goobj.BuiltinName(i)
		got := builtinName(i, first)
		if strings.HasPrefix(want, "type:") != strings.HasPrefix(got, "type:") || strings.HasPrefix(got, "type:") && got != want {
			t.Errorf("builtin %d is %s, not %s", i, want, got)
		}
	}
	if n := goobj.NBuiltin() - first; n != 2*len(builtinTypes) {
		t.Errorf("%d builtin types, want %d", n, 2*len(builtinTypes))
	}
	// These have had the same number in every release.
	for name, got := range map[string][2]int{
		"R_ADDR":        {int(objabi.R_ADDR), 1},
		"R_USETYPE":     {int(objabi.R_USETYPE), 22},
		"R_DWARFSECREF": {int(objabi.R_DWARFSECREF), 31},
		"STEXT":         {int(objabi.STEXT), 1},
		"SDWARFCUINFO":  {int(objabi.SDWARFCUINFO), 12},
		"SDWARFCONST":   {int(objabi.SDWARFCONST), 13},
	} {
		if got[0] != got[1] {
			t.Errorf("%s is %d, and %d in the releases before", name, got[0], got[1])
		}
	}
	if objabi.R_DWTXTADDR_U1 <= objabi.R_DWARFSECREF {
		t.Error("R_DWTXTADDR_U1 comes before R_DWARFSECREF")
	}
}

// TestDamaged reads damaged objects. That may fail, and even panic, which hgo
// recovers from. But it must not read what is not in the object, since that can
// end hgo for good, or take forever.
func TestDamaged(t *testing.T) {
	r := start(t, variant{"-N ", nil})
	good, err := os.ReadFile(r.object(t, r.dir))
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "damaged.o")
	var panics, errs int
	random := rand.New(rand.NewPCG(1, 2))
	for i := range 600 {
		b := slices.Clone(good)
		switch i % 3 {
		case 0:
			b = b[:random.IntN(len(b))]
		case 1: // the tables at the start
			for range 3 {
				b[random.IntN(4000)] = byte(random.Uint32())
			}
		default:
			b[random.IntN(len(b))] ^= 0xff
		}
		if err := os.WriteFile(file, b, 0o600); err != nil {
			t.Fatal(err)
		}
		func() {
			defer func() {
				if recover() != nil {
					panics++
				}
			}()
			_, err := ReadObject(file, "main")
			if err == nil {
				r.p.Changed("main", file)
				var v *View
				if v, err = r.p.All(); err == nil {
					v.Dropped()
				}
			}
			if err != nil {
				errs++
			}
		}()
	}
	if errs == 0 {
		t.Error("no damage was noticed")
	}
	t.Logf("%d errors, %d panics", errs, panics)
}
