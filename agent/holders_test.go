package agent

import (
	"fmt"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"text/template"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/heap"
	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

type conf struct {
	name string
	tags map[string]string
	list []*user
	any  any
	fn   func() string
	next *conf
	nums []int
}

type user struct {
	Name string
	Age  int
}

type account struct {
	id    int
	owner user
}

// These have the values that the tests look for the holders of.
var (
	theConf    *conf
	theValue   conf
	theFunc    func()
	theFuncs   []func() string
	theRegexp  *regexp.Regexp
	theMap     map[string][]string
	thePage    *template.Template
	theNumber  *int8
	theText    string
	theLoop    = &worker{url: strings.ToUpper("static")} // in the image, but for the text
	theLoops   = []*worker{{tags: []string{strings.ToUpper("static")}}, {}}
	theLarge   map[int]*user
	somebody   *conf
	someTags   map[string]string
	someText   string
	someUser   *user
	someValue  conf
	someFunc   func() string
	someNumber *int8
	someWorker *worker
	someList   []string
)

func noteTypes(t *testing.T) {
	t.Helper()
	if err := heap.Start(); err != nil {
		t.Fatal(err)
	}
}

type worker struct {
	url  string
	tags []string
}

func (w *worker) loop() {
	<-stop
	said = w.url
}

var (
	said string
	stop = make(chan bool)
)

func newConf(name string) *conf {
	n := len(name)
	name = strings.Clone(name)
	return &conf{
		name: name, tags: map[string]string{"a": name + name}, list: []*user{{name + "u", n}}, any: &account{id: n},
		fn: func() string { return name + "!" }, next: &conf{name: name + "2"}, nums: []int{n, n},
	}
}

var theCopy = [3]string{"a", "b", "c"}

type limits struct{ max, burst int }

var theLimits = []*limits{{5, 1}, {}} // the compiler puts these where the collector never looks

// hostImage returns what the agent passes to NewHolders.
func hostImage(t *testing.T) heap.Image {
	t.Helper()
	if err := readHostSyms(); err != nil {
		t.Fatal(err)
	}
	var named []uintptr
	for name, p := range hostSyms {
		if !strings.Contains(name, "..stmp_") {
			named = append(named, p)
		}
	}
	return image(named)
}

func holdersOf(t *testing.T, typed bool, vars ...any) *heap.Holders {
	t.Helper()
	var roots []heap.Root
	for _, v := range vars {
		p := reflect.ValueOf(v)
		r := heap.Root{Addr: p.Pointer(), Size: p.Elem().Type().Size()}
		if typed {
			r.Type = heap.TypeOf(p.Elem().Type())
		}
		roots = append(roots, r)
	}
	h, err := heap.NewHolders(roots, hostImage(t), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	h.Own(hostSyms)
	return h
}

// gone looks a few times: what the tests before left is on some stack for a
// while.
func gone(h *heap.Holders) bool {
	for i := range 20 {
		runtime.GC()
		runtime.GC()
		ok := false
		trampoline.Stopped(func() { ok = h.Gone() })
		if ok {
			return true
		}
		if !h.Grow() {
			time.Sleep(time.Duration(i) * time.Millisecond)
		}
	}
	return false
}

func TestHolders(t *testing.T) {
	noteTypes(t)
	reset := func() {
		theConf, theValue = newConf("name"), *newConf("value")
		theFunc, theFuncs = nil, []func() string{newConf("f").fn}
		theRegexp = regexp.MustCompile("^a+$")
		theMap = map[string][]string{"a": {strings.ToUpper("some text that is longer")}}
		thePage = template.Must(template.New("page").Parse("hello {{.}}"))
		theNumber = new(int8)
		theText = strings.ToUpper("the text")
		theLarge = map[int]*user{}
		for i := range 5000 {
			theLarge[i] = &user{Name: fmt.Sprint(i)}
		}
		somebody, someTags, someText, someUser, someValue, someFunc, someNumber, someWorker, someList = nil, nil, "", nil, conf{}, nil, nil, nil, nil
	}
	for name, v := range map[string]any{
		"pointer": &theConf, "struct": &theValue, "functions": &theFuncs, "regexp": &theRegexp, "map": &theMap, "template": &thePage,
		"number": &theNumber, "text": &theText, "image": &theLoop, "images": &theLoops, "numbers of an image": &theLimits, "large map": &theLarge,
	} {
		reset()
		// What has been used is no different.
		theRegexp.MatchString("aaa")
		_ = thePage.Execute(&strings.Builder{}, 1)
		someText = theConf.name + theMap["a"][0]
		if h := holdersOf(t, true, v); !gone(h) {
			t.Errorf("%s: %s has it, %+v, full %v, unclear %v, busy %v", name, who(h), h.Found.Where, h.Full, h.Unclear, h.Busy)
		}
	}
	for _, c := range []struct {
		name string
		v    any
		hold func() any // what the test itself has
	}{
		{"variable", &theConf, func() any { somebody = theConf; return nil }},
		{"field", &theConf, func() any { someTags = theConf.tags; return nil }},
		{"element", &theConf, func() any { someUser = theConf.list[0]; return nil }},
		{"deep", &theConf, func() any { somebody = theConf.next; return nil }},
		{"field's address", &theConf, func() any { return &[]*string{&theConf.name} }},
		{"copy", &theConf, func() any { someValue = *theConf; return nil }},
		{"copy of a struct", &theValue, func() any { someValue = theValue; return nil }},
		{"on the heap", &theConf, func() any { return &[]*conf{theConf} }},
		{"in a map", &theConf, func() any { return map[int]any{1: theConf.any} }},
		{"closure", &theConf, func() any { c := theConf; return func() string { return c.name } }},
		{"method value", &theLoop, func() any { return theLoop.loop }},
		{"large", &theLarge, func() any { someUser = theLarge[4321]; return nil }},
		{"function", &theFuncs, func() any { someFunc = theFuncs[0]; return nil }},
		{"slice of a map", &theMap, func() any { someList = theMap["a"]; return nil }},
		{"elements", &theMap, func() any { return slices.Values(theMap["a"]) }},
		{"regexp", &theRegexp, func() any { return theRegexp.MatchString }},
		{"small", &theNumber, func() any { someNumber = theNumber; return nil }},
		{"image", &theLoop, func() any { someWorker = theLoop; return nil }},
		{"part of an image", &theLoops, func() any { someList = theLoops[0].tags; return nil }},
		{"numbers of an image", &theLimits, func() any { return &[]*limits{theLimits[0]} }},
		{"timer", &theConf, func() any { c := theConf; return time.AfterFunc(time.Hour, func() { said = c.name }) }},
	} {
		reset()
		has := c.hold()
		h := holdersOf(t, true, c.v)
		if gone(h) || h.Found.Where == heap.Nobody {
			t.Errorf("%s: nobody has it, full %v, unclear %v, busy %v", c.name, h.Full, h.Unclear, h.Busy)
		}
		runtime.KeepAlive(has)
	}
	reset()
	// Several variables are one value.
	somebody = theConf
	if h := holdersOf(t, true, &theConf, &somebody); !gone(h) {
		t.Errorf("both: %s has it", who(h))
	}
}

// TestHoldersCopies has new values that point to the copies they are computed in.
func TestHoldersCopies(t *testing.T) {
	noteTypes(t)
	var number int
	p := uintptr(unsafe.Pointer(&theCopy))
	for _, c := range []struct {
		name string
		v    any
		hold func()
		held bool
	}{
		{"nobody", &theConf, func() {}, false},
		{"nobody, and the value has no pointers", &number, func() {}, false},
		{"variable", &theConf, func() { someList = theCopy[:2] }, true},
		{"on the heap", &number, func() { somebody = &conf{list: nil, tags: nil, any: &theCopy[1]} }, true},
		{"its own value", &theConf, func() { theConf = &conf{any: &theCopy[2]} }, true},
	} {
		theConf, somebody, someList = newConf("name"), nil, nil
		c.hold()
		v := reflect.ValueOf(c.v)
		root := heap.Root{Addr: v.Pointer(), Size: v.Elem().Type().Size(), Type: heap.TypeOf(v.Elem().Type())}
		h, err := heap.NewHolders([]heap.Root{root}, hostImage(t), nil, [][2]uintptr{{p, p + unsafe.Sizeof(theCopy)}})
		if err != nil {
			t.Fatal(err)
		}
		h.Own(hostSyms)
		if gone(h) == c.held || h.Copied != c.held {
			t.Errorf("%s: copied %v, %s has it", c.name, h.Copied, who(h))
		}
	}
	somebody, someList = nil, nil
}

func who(h *heap.Holders) string {
	return fmt.Sprintf("%#x in %s %s", h.Found.At, h.Found.Func(), func() string {
		if h.Found.Type == 0 {
			return "?"
		}
		return goloader.TypeName(uintptr(h.Found.Type))
	}())
}

type numbered struct {
	p *int
	n uintptr
}

var someNumbered numbered

// A number can look like a pointer to the value. So can what is left in the end
// of a block that has more room than its values need.
func TestHoldersNumbers(t *testing.T) {
	noteTypes(t)
	for _, c := range []struct {
		name string
		put  func(p uintptr) any
	}{
		{"variable", func(p uintptr) any { someNumbered.n = p; return nil }},
		{"block", func(p uintptr) any { return &numbered{n: p} }},
		{"large block", func(p uintptr) any {
			b := make([]numbered, 100)
			b[50].n = p
			return &b
		}},
		{"end of a block", func(p uintptr) any {
			b := make([]user, 7) // 168 bytes of 176
			*(*uintptr)(unsafe.Add(unsafe.Pointer(&b[0]), 168)) = p
			return &b
		}},
		{"end of a large block", func(p uintptr) any {
			b := make([]user, 42) // 1008 bytes of 1024, with the 8 in front
			*(*uintptr)(unsafe.Add(unsafe.Pointer(&b[0]), 1008)) = p
			return &b
		}},
	} {
		theConf, somebody, someUser = newConf("name"), nil, nil
		has := c.put(uintptr(unsafe.Pointer(theConf)))
		if h := holdersOf(t, true, &theConf); !gone(h) {
			t.Errorf("%s: %s has it", c.name, who(h))
		}
		// A pointer still counts.
		someUser = theConf.list[0]
		if gone(holdersOf(t, true, &theConf)) {
			t.Errorf("%s: nobody has it", c.name)
		}
		runtime.KeepAlive(has)
		someNumbered = numbered{}
	}
}

// Without its type a value is followed all the same, or the answer is no.
func TestHoldersUntyped(t *testing.T) {
	noteTypes(t)
	theConf, somebody = newConf("name"), nil
	if h := holdersOf(t, false, &theConf); !gone(h) {
		t.Errorf("%s has it, unclear %v", who(h), h.Unclear)
	}
	someUser = theConf.list[0]
	if gone(holdersOf(t, false, &theConf)) {
		t.Error("nobody has it")
	}
	someUser = nil
	if h := holdersOf(t, false, &theLoop); gone(h) || !h.Unclear {
		t.Error("it can tell about a value in the image")
	}
}

func TestHoldersGoroutine(t *testing.T) {
	noteTypes(t)
	for name, c := range map[string]struct {
		v     any
		start func()
	}{
		"method":   {&theLoop, func() { go theLoop.loop() }},
		"argument": {&theConf, func() { go func(c *conf) { <-stop; said = c.name }(theConf) }},
		"closure":  {&theFunc, func() { go theFunc() }},
		"busy": {&theConf, func() {
			go func(c *conf) {
				for {
					select {
					case <-stop:
						return
					default:
					}
					for range c.nums {
						c.nums[0]++
					}
				}
			}(theConf)
		}},
	} {
		theConf, somebody, someUser = newConf("name"), nil, nil
		text := fmt.Sprint("text", name)
		theFunc = func() { text := text; <-stop; said = text }
		c.start()
		time.Sleep(10 * time.Millisecond)
		h := holdersOf(t, true, c.v)
		if gone(h) || h.Found.Where != heap.Goroutine {
			t.Errorf("%s: a goroutine has it, not %v %s", name, h.Found.Where, who(h))
		} else if f := h.Found.Func(); !strings.Contains(f, "hotgraft/agent.") {
			t.Errorf("%s: it is in %s", name, f)
		}
		stop <- true
		if h := holdersOf(t, true, c.v); !gone(h) {
			t.Errorf("%s: %s has it after the goroutine is gone", name, who(h))
		}
	}
}

// startOf returns an image of the program from now on.
func startOf(t *testing.T) heap.Image {
	t.Helper()
	im := hostImage(t)
	var err error
	if im.Start, err = heap.TakeSnapshot(goloader.Variables(nil)); err != nil {
		t.Fatal(err)
	}
	return im
}

func plainFunc() string { return "plain" }

// TestHoldersStart compares with what was there before.
func TestHoldersStart(t *testing.T) {
	noteTypes(t)
	var number *int8
	root := func(v any, stays bool) heap.Root {
		p := reflect.ValueOf(v)
		return heap.Root{Addr: p.Pointer(), Size: p.Elem().Type().Size(), Type: heap.TypeOf(p.Elem().Type()), Stays: stays}
	}
	look := func(im heap.Image, r heap.Root) *heap.Holders {
		h, err := heap.NewHolders([]heap.Root{r}, im, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		h.Own(hostSyms)
		return h
	}
	for _, c := range []struct {
		name          string
		v             any
		do            func()
		changed, held bool
	}{
		{"nothing", &theConf, func() {}, false, false},
		{"read", &theMap, func() { said = theMap["a"][0] }, false, false},
		{"field", &theConf, func() { theConf.next.name = "x" }, true, false},
		{"reflection", &theConf, func() { reflect.ValueOf(theConf.list[0]).Elem().FieldByName("Age").SetInt(33) }, true, false},
		{"map", &theMap, func() { theMap["b"] = nil }, true, false},
		{"and back", &theConf, func() { n := theConf.nums[0]; theConf.nums[0]++; theConf.nums[0] = n }, false, false},
		{"small", &theNumber, func() { *theNumber = 3 }, true, false},
		{"next to a small one", &theNumber, func() { *number = 3 }, false, false},
		{"image", &theLimits, func() { theLimits[0].max++ }, true, false},
		{"the same elsewhere", &theConf, func() { someUser = &user{Name: "someone"} }, false, false},
		{"function", &theFuncs, func() { someFunc = theFuncs[0] }, false, true},
		{"address of a variable", &theConf, func() { somebody, _ = theConf.any.(*conf) }, false, true},
		{"what others had", &theFuncs, func() { someValue.fn() }, false, false},
	} {
		theConf, theMap, theNumber, number = newConf("name"), map[string][]string{"a": {strings.ToUpper("text")}}, new(int8), new(int8)
		theConf.any, theFuncs, someValue = &theValue, []func() string{plainFunc}, conf{fn: plainFunc}
		somebody, someUser, someFunc = nil, nil, nil
		max := theLimits[0].max
		im := startOf(t)
		c.do()
		h := look(im, root(c.v, false))
		if ok := gone(h); ok == (c.changed || c.held) || h.Changed != c.changed {
			t.Errorf("%s: changed %v, %s has it", c.name, h.Changed, who(h))
		}
		// Others may have one that only has to be as it was.
		if ok := gone(look(im, root(c.v, true))); ok == c.changed {
			t.Errorf("%s: it stays, but %v", c.name, ok)
		}
		theLimits[0].max = max
	}

	// A new value is as it was when the variable got it.
	theConf = newConf("name")
	im := startOf(t)
	theConf = newConf("other")
	r := root(&theConf, false)
	if h := look(im, r); gone(h) || !h.Changed {
		t.Error("the variable has not changed")
	}
	v := [1]*conf{theConf}
	p := uintptr(unsafe.Pointer(&v))
	im.Start.Set(r.Addr, p, 8)
	bits := [1]byte{1}
	im.Start.Add([][2]uintptr{{p, p + 8}}, [][3]uintptr{{p, p + 8, uintptr(unsafe.Pointer(&bits))}})
	v[0] = nil
	if h := look(im, r); !gone(h) {
		t.Errorf("the new value changed: %v, %s has it", h.Changed, who(h))
	}
	theConf.nums[0]++
	if h := look(im, r); gone(h) || !h.Changed {
		t.Error("the new value has not changed")
	}
	runtime.KeepAlive(&v)
	runtime.KeepAlive(number)
	theConf, theFuncs, someValue, someFunc, somebody = nil, nil, conf{}, nil, nil
}

// TestHoldersNew looks at functions that the new value has too.
func TestHoldersNew(t *testing.T) {
	noteTypes(t)
	type row struct {
		name string
		fn   func() string
	}
	other := func() string { return "other" }
	rows := func(fs ...func() string) []row {
		l := []row{}
		for i, f := range fs {
			l = append(l, row{fmt.Sprint(i), f})
		}
		return l
	}
	one := &conf{fn: plainFunc}
	for _, c := range []struct {
		name     string
		old, new any
		gone     bool
	}{
		{"the same place", rows(plainFunc, other), rows(plainFunc, other), true},
		{"another one changed", rows(plainFunc, other), rows(plainFunc, plainFunc), true},
		{"longer", rows(plainFunc), rows(plainFunc, other), true},
		{"swapped", rows(plainFunc, other), rows(other, plainFunc), false},
		{"also elsewhere", rows(plainFunc, plainFunc), rows(plainFunc, other), false},
		{"without it", rows(plainFunc), rows(), false},
		{"a map", map[string]func() string{"a": plainFunc}, map[string]func() string{"a": plainFunc}, false},
		{"several ways", []*conf{one, one}, []*conf{{fn: plainFunc}, {fn: other}}, false},
		{"none", rows(plainFunc), nil, false},
	} {
		theAny, newAny, someFunc = c.old, c.new, nil
		im := startOf(t)
		someFunc = plainFunc
		p := reflect.ValueOf(&theAny)
		r := heap.Root{Addr: p.Pointer(), Size: 16, Type: heap.TypeOf(p.Type().Elem()), New: reflect.ValueOf(&newAny).Pointer()}
		h, err := heap.NewHolders([]heap.Root{r}, im, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		h.Own(hostSyms)
		if ok := gone(h); ok != c.gone {
			t.Errorf("%s: %v, %s has it", c.name, ok, who(h))
		}
	}
	theAny, newAny, someFunc = nil, nil, nil
}

var theAny, newAny any

// TestUnchangedBusy asks again when the garbage collector is at work.
func TestUnchangedBusy(t *testing.T) {
	if err := readHostSyms(); err != nil {
		t.Fatal(err)
	}
	memory, err := heap.TakeSnapshot(goloader.Variables(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer began.Store(began.Swap(&beginning{memory: memory}))
	done := make(chan bool)
	go func() {
		defer close(done)
		many := make([]*conf, 50_000) // something to do for it
		for i := range many {
			many[i] = &conf{nums: make([]int, 3)}
		}
		for range 60 {
			runtime.GC()
		}
		runtime.KeepAlive(many)
	}()
	in := proto.Init{Vars: []string{"main.x"}, Uses: []proto.Again{{Name: "runtime.buildVersion", Type: "type:string", Size: 16}}}
	for n := 0; ; n++ {
		if err := unchanged(in); err != nil {
			t.Fatalf("after %d times: %v", n, err)
		}
		select {
		case <-done:
			return
		default:
		}
	}
}

func BenchmarkSnapshot(b *testing.B) {
	if err := readHostSyms(); err != nil {
		b.Fatal(err)
	}
	many := map[int]*account{}
	for i := range 100_000 {
		many[i] = &account{i, user{fmt.Sprint(i), i}}
	}
	for b.Loop() {
		if _, err := heap.TakeSnapshot(goloader.Variables(nil)); err != nil {
			b.Fatal(err)
		}
	}
	runtime.KeepAlive(many)
}

func TestPartOf(t *testing.T) {
	o := &olds{names: []string{"example.com/a/b.V", "main.w"}}
	for name, want := range map[string]bool{
		"example.com/a/b..stmp_1": true, "main..stmp_12": true, "example.com/a..stmp_1": false, "example.com..stmp_1": false, "crypto/elliptic..stmp_1": false, "main.w": false, "main.stmp_1": false,
	} {
		if got := o.partOf(name); got != want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

func TestNamed(t *testing.T) {
	o := &olds{names: []string{"main.v"}}
	got := o.named(map[string]uintptr{"runtime.bss": 8, "main..stmp_0": 8, "main.v": 16}, map[string]uintptr{"main..stmp_3": 24, "other..stmp_0": 32})
	if slices.Sort(got); !slices.Equal(got, []uintptr{16, 32}) {
		t.Error(got)
	}
}

func TestPlain(t *testing.T) {
	for v, want := range map[any]bool{0: true, "": true, [2]string{}: true, struct {
		a string
		b int
	}{}: true, new(int): false, any([1]error{}): false} {
		if got := heap.Plain(heap.TypeOf(reflect.TypeOf(v))); got != want {
			t.Errorf("%T: %v", v, got)
		}
	}
	if heap.Plain(0) || heap.Plain(heap.TypeOf(reflect.TypeOf([]string{}))) {
		t.Error("a slice, or nothing, is plain")
	}
}

func BenchmarkHolders(b *testing.B) {
	if err := heap.Start(); err != nil {
		b.Fatal(err)
	}
	many := map[int]*account{}
	for i := range 1_000_000 {
		many[i] = &account{i, user{fmt.Sprint(i), i}}
	}
	theConf = newConf("name")
	h, err := heap.NewHolders([]heap.Root{{Addr: uintptr(unsafe.Pointer(&theConf)), Size: 8, Type: heap.TypeOf(reflect.TypeOf(theConf))}}, image(nil), nil, nil)
	if err != nil {
		b.Fatal(err)
	}
	runtime.GC()
	for b.Loop() {
		trampoline.Stopped(func() { h.Gone() })
	}
	runtime.KeepAlive(many)
}
