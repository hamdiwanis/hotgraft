package agent

import (
	"fmt"
	"os"
	"reflect"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/heap"
	"github.com/hamdiwanis/hotgraft/internal/onpatch"
)

// This file empties the caches in which packages keep what they found out about
// a type with reflect, such as where its fields are. What they have lost they
// find out again. The program runs meanwhile, so each cache is changed the way
// its package does it: under its lock, or with one atomic write. If the lock is
// taken, the cache stays as it is, the search finds it, and there is another
// try.

// syncMaps are caches of the standard library that are a sync.Map.
var syncMaps = []string{
	"reflect.layoutCache",
	"encoding/binary.structSize",
	"encoding/gob.userTypeCache",
	"encoding/json.encoderCache", "encoding/json.fieldCache",
	"encoding/json/v2.lookupArshalerCache", "encoding/json/v2.lookupMarshalerCache", "encoding/json/v2.lookupUnmarshalerCache",
	"encoding/json/v2.structFieldsCache",
	"encoding/xml.tinfoMap",
}

// yamls are the packages that have a map structMap with the lock fieldMapMutex.
var yamls = []string{
	"gopkg.in/yaml.v2", "gopkg.in/yaml.v3",
	"go.yaml.in/yaml/v2", "go.yaml.in/yaml/v3",
	"sigs.k8s.io/yaml/goyaml.v2", "sigs.k8s.io/yaml/goyaml.v3",
}

// cacheTypes are the types of the caches that are not in a variable: a program can
// have any number of them. Such a type is a struct with a sync.Mutex and either
// a map or an atomic.Value with a map that is never changed.
var cacheTypes = []struct{ pkg, name, lock, cache string }{
	{"github.com/go-playground/validator/v10", "structCache", "lock", "m"},
	{"github.com/go-playground/validator", "structCache", "lock", "m"},
	{"gopkg.in/go-playground/validator.v9", "structCache", "lock", "m"},
	{"github.com/jmoiron/sqlx/reflectx", "Mapper", "mutex", "cache"},
}

// maxObjects is how many of them are looked for.
const maxObjects = 1024

// forget empties all of them, and lets the program empty its own.
func (ls *layouts) forget() error {
	if err := beforeTypeChange(); err != nil {
		return ls.fail("and " + err.Error())
	}
	for _, name := range syncMaps {
		if m := syncMap(name); m != nil {
			m.Clear()
		}
	}
	ls.forgetGob()
	for _, pkg := range yamls {
		pkg = goloader.PathToPrefix(pkg)
		m, lock := variable(pkg+".structMap"), variable(pkg+".fieldMapMutex")
		if m == 0 || lock == 0 || goloader.HostType("type:map[reflect.Type]*"+pkg+".structInfo") == 0 {
			continue
		}
		if lock := (*sync.RWMutex)(pointer(lock)); lock.TryLock() {
			clear(*(*map[reflect.Type]unsafe.Pointer)(pointer(m)))
			lock.Unlock()
		}
	}
	forgetGoJSON()
	forgetObjects()
	return nil
}

// beforeTypeChange calls the functions registered with reload.BeforeTypeChange.
func beforeTypeChange() error {
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, f := range onpatch.Before() {
			ran := make(chan struct{})
			go func() { // see runCallbacks
				defer close(ran)
				defer func() {
					if r := recover(); r != nil {
						fmt.Fprintf(os.Stderr, "hotgraft: a function registered with reload.BeforeTypeChange panicked: %v\n%s", r, debug.Stack())
					}
				}()
				f()
			}()
			<-ran
		}
	}()
	select {
	case <-done:
		return nil
	case <-time.After(layoutLimit):
		return fmt.Errorf("a function registered with reload.BeforeTypeChange did not return within %v", layoutLimit)
	}
}

// forgetGob is for encoding/gob, which numbers the types. An encoder that is in
// use, of a connection for example, has sent the numbers of the types it knows.
// So only the changed types, and those that have one in them, may get another.
func (ls *layouts) forgetGob() {
	const pkg = "encoding/gob."
	typesAt, infosAt, lock := variable(pkg+"types"), variable(pkg+"typeInfoMap"), variable(pkg+"typeLock")
	mt := typeAt(goloader.HostType("type:map[reflect.Type]" + pkg + "gobType"))
	if typesAt == 0 || infosAt == 0 || lock == 0 || mt == nil {
		return
	}
	mu := (*sync.Mutex)(pointer(lock))
	if !mu.TryLock() {
		return
	}
	defer mu.Unlock()
	types := reflect.NewAt(mt, pointer(typesAt)).Elem()
	uses := map[int64][]int64{} // the numbers of what is in a type
	gone := map[int64]bool{}
	for it := types.MapRange(); it.Next(); {
		id, in := gobIDs(it.Value().Elem().Elem())
		uses[id] = in
		if ls.search.Concerns(heap.TypeOf(it.Key().Interface().(reflect.Type))) {
			gone[id] = true
		}
	}
	for more := len(gone) > 0; more; {
		more = false
		for id, in := range uses {
			for _, i := range in {
				if gone[i] && !gone[id] {
					gone[id], more = true, true
				}
			}
		}
	}
	if len(gone) == 0 {
		return
	}
	for it := types.MapRange(); it.Next(); {
		if id, _ := gobIDs(it.Value().Elem().Elem()); gone[id] {
			types.SetMapIndex(it.Key(), reflect.Value{})
		}
	}
	// This one is read without the lock, and replaced as a whole.
	infos := (*atomic.Value)(pointer(infosAt))
	old := reflect.ValueOf(infos.Load())
	if old.Kind() != reflect.Map {
		return
	}
	kept := reflect.MakeMap(old.Type())
	for it := old.MapRange(); it.Next(); {
		if !gone[it.Value().Elem().FieldByName("id").Int()] {
			kept.SetMapIndex(it.Key(), it.Value())
		}
	}
	infos.Store(kept.Interface())
}

// gobIDs returns the number of a type of encoding/gob, given as the struct that
// describes it, and those of the types it is made of.
func gobIDs(t reflect.Value) (id int64, in []int64) {
	if t.Kind() != reflect.Struct {
		return 0, nil
	}
	if c := t.FieldByName("CommonType"); c.IsValid() {
		id = c.FieldByName("Id").Int()
	}
	for _, name := range []string{"Key", "Elem"} {
		if f := t.FieldByName(name); f.IsValid() {
			in = append(in, f.Int())
		}
	}
	if fs := t.FieldByName("Field"); fs.IsValid() {
		for i := range fs.Len() {
			in = append(in, fs.Index(i).FieldByName("Id").Int())
		}
	}
	return id, in
}

// forgetGoJSON is for github.com/goccy/go-json before v0.11. It keeps what it
// knows about a type in a slice, at an index that it computes from the address
// of the type. Of a decoder, nothing says which type it is for, so the search
// would not find it. Later versions have other types behind the same names, but
// not the map.
func forgetGoJSON() {
	const pkg = "github.com/goccy/go-json/internal/"
	for _, c := range []struct {
		list, more string
		words      int // of an element
	}{
		{pkg + "decoder.cachedDecoder", pkg + "decoder.cachedDecoderMap", 2},
		{pkg + "encoder.cachedOpcodeSets", pkg + "encoder.cachedOpcodeMap", 1},
	} {
		list, more := variable(c.list), variable(c.more)
		if list == 0 || more == 0 {
			continue
		}
		atomic.StorePointer((*unsafe.Pointer)(pointer(more)), nil)
		// Its length stays the same, so that one write is enough.
		if s := (*[]unsafe.Pointer)(pointer(list)); len(*s) > 0 {
			empty := make([]unsafe.Pointer, len(*s)*c.words)
			atomic.StorePointer((*unsafe.Pointer)(unsafe.Pointer(s)), unsafe.Pointer(&empty[0]))
		}
	}
}

// forgetObjects empties the caches with one of cacheTypes.
func forgetObjects() {
	var types []heap.Type
	kinds := map[heap.Type]int{}
	for i, o := range cacheTypes {
		if t := goloader.HostType("type:" + goloader.PathToPrefix(o.pkg) + "." + o.name); t != 0 {
			types = append(types, heap.Type(t))
			kinds[heap.Type(t)] = i
		}
	}
	if len(types) == 0 {
		return
	}
	for _, v := range heap.Values(types, maxObjects) {
		o := cacheTypes[kinds[v.Type]]
		s := reflect.NewAt(typeAt(uintptr(v.Type)), v.At).Elem()
		if s.Kind() != reflect.Struct {
			continue
		}
		lock, cache := s.FieldByName(o.lock), s.FieldByName(o.cache)
		if !lock.IsValid() || lock.Type() != reflect.TypeFor[sync.Mutex]() || !cache.IsValid() {
			continue
		}
		mu := (*sync.Mutex)(lock.Addr().UnsafePointer())
		if !mu.TryLock() {
			continue
		}
		at := cache.Addr().UnsafePointer()
		if cache.Kind() == reflect.Map {
			reflect.NewAt(cache.Type(), at).Elem().Clear()
		} else if cache.Type() == reflect.TypeFor[atomic.Value]() {
			a := (*atomic.Value)(at)
			if m := reflect.ValueOf(a.Load()); m.Kind() == reflect.Map {
				a.Store(reflect.MakeMap(m.Type()).Interface())
			}
		}
		mu.Unlock()
	}
}

// pointer is for the address of a variable, which the garbage collector does
// not move or free.
func pointer(addr uintptr) unsafe.Pointer { return *(*unsafe.Pointer)(unsafe.Pointer(&addr)) }

// typeAt returns the type with the descriptor at p, nil if that is 0.
func typeAt(p uintptr) reflect.Type {
	if p == 0 {
		return nil
	}
	v := [2]unsafe.Pointer{pointer(p)}
	return reflect.TypeOf(*(*any)(unsafe.Pointer(&v)))
}
