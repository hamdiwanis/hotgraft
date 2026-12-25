package debuginfo

import (
	"debug/elf"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// running is a program with patches, without a process: the tests say where
// the code of a patch is.
type running struct {
	*app
	p     *Program
	at    map[string][]uint64 // the places of each function, the newest last
	next  uint64              // where the next patch goes
	files []string            // what the agent has on its list
	ran   map[string]*Object  // the running code, by package
	old   map[string]bool     // functions a debugger has old lines for
	keeps map[string]bool     // functions whose old code goes on without a jump to the new
}

func start(t *testing.T, v variant) *running {
	t.Helper()
	a := buildApp(t, v)
	r := &running{app: a, at: map[string][]uint64{}, next: 0x7f0000000000, ran: maps.Clone(a.objects)}
	dir := t.TempDir()
	base := filepath.Join(dir, "program")
	var own []string
	for pkg := range a.objects {
		own = append(own, pkg)
	}
	before, err := exec.Command(a.exe).Output()
	if err != nil {
		t.Fatal(err)
	}
	if r.p, err = New(a.exe, dir, base, own, a.dynamic); err != nil {
		t.Fatal(err)
	}
	if after, err := exec.Command(a.exe).CombinedOutput(); err != nil || string(after) != string(before) {
		t.Fatalf("the program does not run any more as before: %v\n%s", err, after)
	}
	objects := map[string]string{}
	for d, pkg := range a.own {
		if d == a.dir {
			pkg = "main"
		}
		objects[pkg] = r.object(t, d)
	}
	if err := r.p.Started(r.exe, objects); err != nil {
		t.Fatal(err)
	}
	for _, pl := range r.p.places {
		if pl.code == "" && !strings.HasSuffix(pl.was, ".init") {
			t.Errorf("the code of %s in the program is not known", pl.was)
		}
		r.at[pl.was] = []uint64{pl.at}
	}
	r.files = []string{base}
	return r
}

// object compiles a package and returns the file.
func (r *running) object(t *testing.T, dir string) string {
	t.Helper()
	res := r.compile(t, dir)
	file := filepath.Join(t.TempDir(), "o") // Builder uses the names again
	b, err := os.ReadFile(res.Object)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func (r *running) edit(t *testing.T, file string, oldnew ...string) {
	t.Helper()
	file = filepath.Join(r.dir, file)
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for i := 0; i < len(oldnew); i += 2 {
		if strings.Count(s, oldnew[i]) != 1 {
			t.Fatalf("%q is not in %s once", oldnew[i], file)
		}
		s = strings.Replace(s, oldnew[i], oldnew[i+1], 1)
	}
	if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// patch does what hgo and the agent do after a save of the packages in dirs.
func (r *running) patch(t *testing.T, dirs ...string) {
	t.Helper()
	var req proto.Request
	l := &proto.Loaded{List: r.p.list, Text: r.next, Types: r.next + 1<<20, Funcs: map[string]uint64{}, TypeAddrs: map[string]uint64{}}
	files := map[string]string{}
	for _, d := range dirs {
		pkg := r.own[filepath.Join(r.dir, d)]
		if d == "." {
			pkg = "main"
		}
		files[pkg] = r.object(t, filepath.Join(r.dir, d))
		o := r.objects[pkg]
		req.Packages = append(req.Packages, proto.Package{Object: files[pkg], PkgPath: pkg})
		for name, f := range o.funcs {
			old := r.ran[pkg].funcs[name]
			if strings.HasSuffix(name, ".init") || old != nil && old.id() == f.id() {
				continue
			}
			l.Funcs[name] = r.next
			for _, from := range r.at[name] {
				if r.keeps[name] {
					break
				}
				l.Jumps = append(l.Jumps, [2]uint64{from, r.next})
			}
			r.at[name] = append(r.at[name], r.next)
			r.next = (r.next + uint64(len(f.data)) + 31) &^ 31
		}
		for name := range o.types {
			if r.p.x.types[strings.TrimPrefix(name, "type:")] == 0 {
				l.TypeAddrs[name] = l.Types + uint64(16*len(l.TypeAddrs)+16)
			}
		}
		r.ran[pkg] = o
	}
	r.next += 1 << 21
	if len(l.Funcs) > 0 { // otherwise the agent is not asked
		if err := r.p.Patched(req, &proto.Response{OK: true, Loaded: l}); err != nil {
			t.Fatal(err)
		}
	}
	for pkg, file := range files {
		r.p.Changed(pkg, file)
	}
}

func (r *running) publish(t *testing.T, view func() (*View, error)) *View {
	t.Helper()
	v, err := view()
	if err != nil {
		t.Fatal(err)
	}
	if v.Replace {
		r.files = nil
	}
	r.files = append(r.files, v.Files...)
	r.old = map[string]bool{}
	for _, f := range v.Behind {
		r.old[f] = true
	}
	v.Published()
	return v
}

// check compares what a debugger says that reads the files on the list with
// what one says about a fresh build of the program as it is now.
func (r *running) check(t *testing.T) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "fresh")
	r.build(t, exe)
	want := readInfo(t, nil, exe)
	starts := map[uint64]bool{}
	for _, at := range r.at {
		for _, a := range at {
			starts[a] = true
		}
	}
	got := readInfo(t, starts, r.files...)
	n := 0
	for name, f := range want.funcs {
		if strings.HasSuffix(name, ".init") {
			continue // compiled with another setting
		}
		at := r.at[name]
		if len(at) == 0 {
			t.Errorf("%s is nowhere", name)
			continue
		}
		now := at[len(at)-1]
		g := got.find(now)
		if g == nil || g.at != now || g.name != name {
			t.Errorf("%s: a debugger finds %+v", name, g)
			continue
		}
		if last := got.find(g.high - 1); last != g {
			t.Errorf("the last byte of %s: a debugger finds %+v", name, last)
		}
		if err := g.same(f); (err != nil) != r.old[name] {
			t.Errorf("%s: %v", name, err)
		}
		target := now
		if r.keeps[name] {
			target = 0
		}
		for _, old := range at[:len(at)-1] {
			for _, pc := range []uint64{old, old + 3} {
				if g := got.find(pc); g == nil || g.at != old || g.name != name+"·replaced" || g.trampoline != target || len(g.says) > 1 {
					t.Errorf("the old %s: a debugger finds %+v, want a jump to %#x", name, g, target)
				}
			}
		}
		n++
	}
	if n < 20 {
		t.Errorf("only %d functions", n)
	}
	for name, v := range want.vars {
		if got.vars[name] != v && !strings.HasPrefix(name, "const ") {
			if _, typ, _ := strings.Cut(v, " "); !strings.HasSuffix(got.vars[name], " "+typ) { // a fresh build has it elsewhere
				t.Errorf("%s:\n got %s\nwant %s", name, got.vars[name], v)
			}
		}
	}
	r.checkFrames(t)
}

// checkFrames looks for the frame information of all loaded functions.
func (r *running) checkFrames(t *testing.T) {
	t.Helper()
	have := map[uint64]bool{}
	for _, file := range r.files {
		f, err := elf.Open(file)
		if err != nil {
			t.Fatal(err)
		}
		b, err := f.Section(".debug_frame").Data()
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		for ; len(b) > 0; b = b[le.Uint32(b)+4:] {
			if le.Uint32(b[4:]) != 0xffffffff {
				at := le.Uint64(b[8:])
				if have[at] {
					t.Errorf("%#x has two frames", at)
				}
				have[at] = true
			}
		}
	}
	for name, at := range r.at {
		for _, a := range at {
			if a >= 0x7f0000000000 && !have[a] {
				t.Errorf("%s at %#x has no frame", name, a)
			}
		}
	}
}

// firstEdit adds lines, a variable of a new type and a function, and moves
// the functions below it.
func (r *running) firstEdit(t *testing.T) {
	r.edit(t, "shop/shop.go",
		"const Tax = 19\n", "const Tax = 19\n\n// Moves all below.\n\ntype discount struct {\n\tcents int64\n\tby    map[string]*Order\n}\n",
		"\to.Lock()\n", "\td := &discount{cents: int64(len(o.items)), by: map[string]*Order{\"x\": o}}\n\tcents -= lower(d)\n\to.Lock()\n",
		"func (o *Order) Total()", "func lower(d *discount) int64 {\n\tn := d.cents * 2\n\treturn n\n}\n\nfunc (o *Order) Total()")
}

func (r *running) secondEdit(t *testing.T) {
	r.edit(t, "main.go",
		"\t\thalf := i / 2\n", "\t\thalf := i / 3\n\t\thalf++\n",
		"var buf [64]byte\n", "var buf [32]byte\n")
	r.edit(t, "shop/shop.go", "\tn := d.cents * 2\n", "\tn := d.cents\n\tn *= 4\n", "// Moves all below.\n", "// Moves\n// all\n// below.\n")
}

func TestProgram(t *testing.T) { variants(t, testProgram) }

func testProgram(t *testing.T, v variant) {
	r := start(t, v)
	r.check(t)
	for _, u := range readInfo(t, nil, r.exe).all {
		t.Errorf("the program still has %s", u.name)
	}

	// Nobody is attached.
	r.firstEdit(t)
	r.patch(t, "shop")
	r.publish(t, r.p.All)
	r.check(t)
	if r.p.Stale() {
		t.Error("stale")
	}
	if len(r.files) != 3 { // the program, what is new, and what needs the new types
		t.Errorf("%d files", len(r.files))
	}

	// Now a debugger is.
	files := slices.Clone(r.files)
	r.secondEdit(t)
	r.patch(t, "shop", ".")
	r.publish(t, r.p.New)
	r.check(t)
	r.edit(t, "main.go", "\t\thalf++\n", "", "half := i / 3", "half := i / 4")
	r.patch(t, ".")
	r.publish(t, r.p.New)
	r.check(t)
	if !r.p.Stale() {
		t.Error("not stale")
	}
	if !slices.Equal(files, r.files[:len(files)]) {
		t.Errorf("the files were %q, and are %q", files, r.files)
	}
	n := len(r.files)
	r.publish(t, r.p.New)
	if len(r.files) != n {
		t.Error("another file without a change")
	}

	// It is gone.
	r.publish(t, r.p.All)
	r.check(t)
	if left, _ := filepath.Glob(filepath.Join(r.p.dir, "*")); len(left) != len(r.files)+1 { // and base
		t.Errorf("%q are left, and used %q", left, r.files)
	}
}

// TestMoved moves the lines of functions often enough that the entries which
// take over from each other begin in the functions before them.
func TestMoved(t *testing.T) {
	r := start(t, variant{flags: "-N "})
	// 40 are more than there is between two functions. The one in front of
	// main.state is short, but how short depends on the architecture.
	for n := 0; n < 40 || len(r.old) == 0; n++ {
		if n == 200 {
			t.Fatal("still room for the new lines of main.state")
		}
		r.edit(t, "main.go", "func state(", "\nfunc state(")
		r.patch(t, ".")
		r.publish(t, r.p.New)
	}
	inside := 0
	for _, pl := range r.p.places {
		for _, other := range r.p.places {
			if other.at < pl.first && pl.first < other.at+other.size {
				inside++
			}
		}
	}
	if inside < 3 {
		t.Errorf("only %d entries begin in another function", inside)
	}
	r.check(t)
	// Now the function in front of it is too short for more.
	if !maps.Equal(r.old, map[string]bool{"main.state": true}) {
		t.Errorf("old lines for %v, want main.state", r.old)
	}
	r.publish(t, r.p.All)
	r.check(t)
	if len(r.old) > 0 {
		t.Errorf("still old lines for %v", r.old)
	}
}

// TestConstants is about constants that change while a debugger is attached,
// which goes on to show the old value.
func TestConstants(t *testing.T) {
	r := start(t, variant{flags: "-N "})
	patch := func(old, new string, want ...string) {
		t.Helper()
		r.edit(t, "main.go", old, new)
		r.patch(t, ".")
		if v := r.publish(t, r.p.New); !slices.Equal(v.Constants, want) {
			t.Errorf("%s: old values of %q, want %q", new, v.Constants, want)
		}
	}
	patch("const limit = 40", "const limit = 41", "main.limit")
	patch("half := i / 2", "half := i / 3") // no news
	patch("const limit = 41", "const limit = 40")
	patch("const limit = 40", "const limit, more = 42, 1", "main.limit")
	r.publish(t, r.p.All)
	r.check(t)
	if got := readInfo(t, nil, r.files...).vars["const main.limit"]; !strings.HasPrefix(got, "42 ") {
		t.Errorf("limit is %s, want 42", got)
	}
	patch("idle mode = iota", "idle mode = iota + 1", "main.busy", "main.idle")
}

// TestKept is about old code that goes on, as of a closure that captures other
// variables now. Its lines and variables are not those of the new code.
func TestKept(t *testing.T) {
	r := start(t, variant{flags: "-N "})
	r.keeps = map[string]bool{"main.counter.func1": true}
	r.edit(t, "main.go", "\t\tn += step\n", "\t\tn += step\n\t\tn += len(orders)\n")
	r.patch(t, ".")
	r.publish(t, r.p.New)
	r.check(t)
	r.publish(t, r.p.All)
	r.check(t)
}

// TestHidden is about the view for when nothing better works.
func TestHidden(t *testing.T) {
	r := start(t, variant{flags: "-N "})
	r.firstEdit(t)
	r.patch(t, "shop")
	r.publish(t, r.p.Hidden)
	got := readInfo(t, nil, r.files...)
	if got.funcs["main.loop"] == nil {
		t.Error("main.loop is hidden, which did not change")
	}
	for _, f := range got.all {
		if strings.HasPrefix(f.name, "example.com/app/shop.") {
			t.Errorf("%s is not hidden", f.name)
		}
	}
	r.publish(t, r.p.All)
	r.check(t)
}
