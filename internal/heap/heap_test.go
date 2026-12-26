// These tests need the flags that hgo builds a program with:
//
//	go test -gcflags=all=-l "-ldflags=-checklinkname=0 -s=false" ./internal/heap
package heap

import (
	"os"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
)

//go:linkname stopTheWorld runtime.stopTheWorld
func stopTheWorld(reason uint8) worldStop

//go:linkname startTheWorld runtime.startTheWorld
func startTheWorld(w worldStop)

type worldStop struct {
	reason                                      uint8
	startedStopping, finishedStopping, stopping int64
}

// What makes a type writable while the search runs is no use of the type.
func TestUnprotect(t *testing.T) {
	if err := Start(); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []reflect.Type{reflect.TypeFor[user](), reflect.TypeFor[account]()} {
		s := NewSearch([]Type{TypeOf(typ)}, nil, false, nil, nil, nil)
		// Also if the type were at the beginning of a page.
		for _, about := range []Type{TypeOf(typ), TypeOf(typ) &^ Type(os.Getpagesize()-1)} {
			s.about, s.lo, s.hi = []Type{about}, about, about
			restore, err := mmap.Unprotect(uintptr(TypeOf(typ)), 8)
			if err != nil {
				t.Fatal(err)
			}
			if !search(s) {
				t.Errorf("%v: found %d at %#x, in a value of type %#x", typ, s.Count, s.At, s.In)
			}
			if err := restore(); err != nil {
				t.Error(err)
			}
			runtime.KeepAlive(restore)
		}
	}
}

type user struct {
	Name string
	Age  int
}

type account struct {
	id    int
	owner user
}

type big struct {
	users [100]user
}

func start(t *testing.T) {
	t.Helper()
	if err := Start(); err != nil {
		t.Fatal(err)
	}
}

type numbers struct{ a, b, c int }

func search(s *Search) bool {
	runtime.GC()
	runtime.GC()
	w := stopTheWorld(0)
	ok := s.Gone()
	startTheWorld(w)
	return ok
}

func users(values bool, about ...reflect.Type) *Search {
	var a []Type
	for _, t := range about {
		a = append(a, TypeOf(t))
	}
	return NewSearch([]Type{TypeOf(reflect.TypeFor[user]()), TypeOf(reflect.TypeFor[numbers]())}, a, values, nil, nil, nil)
}

func TestSpan(t *testing.T) {
	start(t)
	for _, v := range []any{new(user), new(account), new(big), new([5000]user), new([3]user), new([48]byte), new([20]*int)} {
		p := reflect.ValueOf(v).Pointer()
		s := spanOfHeap(p)
		if s == nil {
			t.Fatalf("%T: no span", v)
		}
		size := s.size
		if base := objBase(s, p); base != s.start+(p-s.start)/size*size || p-base > 8 {
			t.Errorf("%T at %#x in a span at %#x with %d of %d bytes, begins at %#x", v, p, s.start, s.count, size, base)
		}
		if want := reflect.TypeOf(v).Elem(); Type(typeAt(objBase(s, p))) != TypeOf(want) {
			t.Errorf("%T: noted %#x, want %#x", v, typeAt(objBase(s, p)), TypeOf(want))
		}
	}
}

func TestSearch(t *testing.T) {
	start(t)
	if s := users(true); !search(s) {
		t.Fatalf("found %d of %#x before there was one, about %v, busy %v", s.Count, s.Type, s.About, s.Busy)
	}
	for name, v := range map[string]any{
		"value":       &user{"a", 1},
		"in a struct": &account{},
		"large":       new(big),
		"huge":        make([]user, 10000),
		"slice":       append([]user(nil), user{}),
		"key":         map[user]int{{}: 1},
		"map":         map[int]account{1: {}},
		"large map": func() any {
			m := map[int]user{}
			for i := range 1000 {
				m[i] = user{}
			}
			return m
		}(),
		"channel":                  make(chan user, 1),
		"channel without a buffer": make(chan user),
		"channel of numbers":       make(chan numbers, 3),
		"closure":                  func() any { u := user{"b", 2}; return func() string { return u.Name } }(),
		"interface":                any(user{"c", 3}),
	} {
		s := users(true)
		if search(s) || s.About || s.Count == 0 || !s.Has(s.Type) {
			t.Errorf("%s: found nothing: count %d, about %v", name, s.Count, s.About)
		}
		runtime.KeepAlive(v)
	}
	if s := users(true); !search(s) {
		t.Errorf("found %d after they were gone, %#x", s.Count, s.Type)
	}
	keep := []any{new(*user), make([]*user, 3), make(chan *user), make(chan *user, 3), map[string]*user{"": nil}, []user{}, new(func(user))}
	if s := users(true); !search(s) {
		t.Errorf("found %d in pointers without a value", s.Count)
	}
	runtime.KeepAlive(keep)
}

// The runtime rounds the size of a value up and doesn't clear what that adds, so
// the address of a type can be there from an earlier value.
func TestRoundedUp(t *testing.T) {
	start(t)
	for _, v := range []any{new([27]*byte), new([75]*byte)} { // the second one has its type in front
		p, size := reflect.ValueOf(v).Pointer(), reflect.TypeOf(v).Elem().Size()
		if s := spanOfHeap(p); objBase(s, p)+s.size < p+size+8 {
			t.Fatalf("%T: nothing behind it in a block of %d bytes", v, s.size)
		}
		last := func(off uintptr) *uintptr { return (*uintptr)(unsafe.Add(reflect.ValueOf(v).UnsafePointer(), off)) }
		*last(size) = uintptr(TypeOf(reflect.TypeFor[user]()))
		if s := users(true); !search(s) {
			t.Errorf("%T: found what is behind it", v)
		}
		*last(size), *last(size - 8) = 0, uintptr(TypeOf(reflect.TypeFor[user]()))
		if s := users(true); search(s) || !s.About {
			t.Errorf("%T: did not find its last word", v)
		}
		*last(size - 8) = 0
		runtime.KeepAlive(v)
	}
}

func TestAbout(t *testing.T) {
	start(t)
	ptr := reflect.TypeFor[*user]()
	if s := users(true, ptr); !search(s) {
		t.Fatalf("found %d, %#x", s.Count, s.Type)
	}
	var m sync.Map
	m.Store(ptr.Elem(), 1)
	if s := users(true, ptr); search(s) || !s.About {
		t.Error("did not find a type in a sync.Map")
	}
	m.Clear()
	sink = map[uintptr]string{uintptr(TypeOf(ptr)): "x"}
	if s := users(false, ptr); search(s) || !s.About {
		t.Error("did not find the address of a type")
	}
	sink = nil
	// A value in an interface says nothing about the fields.
	boxes := map[string]any{"u": &user{"d", 4}, "v": user{"e", 5}}
	if s := users(false, ptr); !search(s) {
		t.Errorf("an interface counted, %d", s.Count)
	}
	runtime.KeepAlive(boxes)
	var data = [2]uintptr{uintptr(TypeOf(ptr)), 0}
	p := uintptr(unsafe.Pointer(&data))
	s := NewSearch(nil, []Type{TypeOf(ptr)}, false, [][2]uintptr{{p, p + 16}}, nil, nil)
	if search(s) {
		t.Error("did not find a type in a variable")
	}
	runtime.KeepAlive(&data)
}

func BenchmarkAlloc(b *testing.B) {
	b.Run("before", alloc)
	if err := Start(); err != nil {
		b.Fatal(err)
	}
	b.Run("after", alloc)
}

var sink any

func alloc(b *testing.B) {
	for range b.N {
		sink = &user{"a", 1}
	}
}

func TestValues(t *testing.T) {
	start(t)
	big := new(big)
	kept := []any{new(account), new(account), big, new(user), &struct {
		n int
		a account
	}{}}
	for range 100 {
		sink = new(account)
	}
	sink = nil
	types := []Type{TypeOf(reflect.TypeFor[account]()), TypeOf(reflect.TypeOf(big).Elem())}
	found := map[unsafe.Pointer]Type{}
	for _, v := range Values(types, 1000) {
		found[v.At] = v.Type
	}
	for i, v := range kept {
		want := Type(0)
		if i < 3 {
			want = TypeOf(reflect.TypeOf(v).Elem())
		}
		if got := found[reflect.ValueOf(v).UnsafePointer()]; got != want {
			t.Errorf("%T: found as %#x, want %#x", v, got, want)
		}
	}
	if n := len(found); n < 3 || n > 10 {
		t.Errorf("found %d, 3 are in use", n)
	}
	if n := len(Values(types, 2)); n != 2 {
		t.Errorf("found %d with a limit of 2", n)
	}
	runtime.KeepAlive(kept)
}

func TestClosures(t *testing.T) {
	start(t)
	n, large := 1, [100]int{}
	for name, f := range map[string]func() int{
		"small": func() int { n++; return n },
		"large": func() int { return large[n%len(large)] },
	} {
		kept := []any{f, []uintptr{**(**uintptr)(unsafe.Pointer(&f)) + 1, 2, 3}} // only the first is a closure
		s := users(false)
		code := **(**uintptr)(unsafe.Pointer(&f))
		s.Closures = []uintptr{code - 1, code, code + 1}
		if search(s) || s.Closure != code {
			t.Errorf("%s: found %#x, want %#x", name, s.Closure, code)
		}
		s.Closures = []uintptr{code - 1, code + 1}
		if !search(s) {
			t.Errorf("%s: found %#x", name, s.Closure)
		}
		runtime.KeepAlive(kept)
	}
}

type text struct{ s string }

var list []any

// hold has v on its stack, and doesn't know what it is.
//
//go:noinline
func hold(c chan bool, v any) {
	c <- true
	<-c
	list = append(list, v)
}

func TestNameless(t *testing.T) {
	start(t)
	name := strings.Repeat("x", len(os.Args)+3)
	search := func() (*Search, bool) {
		s := NewSearch([]Type{TypeOf(reflect.TypeFor[text]())}, nil, true, nil, nil, nil)
		return s, search(s)
	}
	list = []any{1, text{name}}
	if s, gone := search(); gone || s.About || s.Type != TypeOf(reflect.TypeFor[text]()) {
		t.Errorf("one in a list: %v, found %d of %#x, about %v", gone, s.Count, s.Type, s.About)
	}
	list = nil

	c := make(chan bool)
	go func() {
		hold(c, text{name})
		list = nil
		c <- true
	}()
	<-c
	if s, gone := search(); gone || s.About {
		t.Errorf("one on a stack: %v, found %d, about %v", gone, s.Count, s.About)
	}
	c <- true
	<-c
	if s, gone := search(); !gone {
		t.Errorf("found %d at %#x, about %v", s.Count, s.At, s.About)
	}
}
