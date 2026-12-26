package agent

import (
	"fmt"
	"os"
	"reflect"
	"runtime/debug"
	"strings"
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

// syncMaps are caches in a variable that is a sync.Map.
var syncMaps = []string{
	"reflect.layoutCache",
	"encoding/binary.structSize",
	"encoding/gob.userTypeCache",
	"encoding/json.encoderCache", "encoding/json.fieldCache",
	"encoding/json/v2.lookupArshalerCache", "encoding/json/v2.lookupMarshalerCache", "encoding/json/v2.lookupUnmarshalerCache",
	"encoding/json/v2.structFieldsCache",
	"encoding/xml.tinfoMap",
	"github.com/jackc/pgx/v5.namedStructFieldMap", "github.com/jackc/pgx/v5.positionalStructFieldMap",
	"gorm.io/gorm/schema.normalPool",
}

// yamls are the packages that have a map structMap with the lock fieldMapMutex.
var yamls = []string{
	"gopkg.in/yaml.v2", "gopkg.in/yaml.v3",
	"go.yaml.in/yaml/v2", "go.yaml.in/yaml/v3",
	"sigs.k8s.io/yaml/goyaml.v2", "sigs.k8s.io/yaml/goyaml.v3",
}

// cacheTypes are the types of the caches that are not in a variable: a program
// can have any number of them. forget gets a value of that type, as it is in
// the program.
var cacheTypes = []struct {
	pkg, name string
	forget    func(ls *layouts, v reflect.Value)
}{
	{"github.com/go-playground/validator/v10", "structCache", locked("lock", "m")},
	{"github.com/go-playground/validator", "structCache", locked("lock", "m")},
	{"gopkg.in/go-playground/validator.v9", "structCache", locked("lock", "m")},
	{"github.com/jmoiron/sqlx/reflectx", "Mapper", locked("mutex", "cache")},
	{"github.com/gorilla/schema", "cache", locked("l", "m")},
	{"gorm.io/gorm", "Config", forgetGorm},
	{"github.com/json-iterator/go", "frozenConfig", forgetJSONIterator},
	{"github.com/modern-go/reflect2", "frozenConfig", forgetReflect2},
	{"github.com/goccy/go-json/internal/runtime", "typeTable", forgetTypeTable},
}

// cacheVars are variables with a pointer to a cache of cacheTypes, also in an
// interface, which can be from before the agent was there.
var cacheVars = []string{
	"github.com/modern-go/reflect2.ConfigUnsafe", "github.com/modern-go/reflect2.ConfigSafe",
	"github.com/json-iterator/go.ConfigDefault", "github.com/json-iterator/go.ConfigCompatibleWithStandardLibrary", "github.com/json-iterator/go.ConfigFastest",
}

// maxObjects is how many of them are looked for.
const maxObjects = 1024

// forget empties all of them, and lets the program empty its own.
func (ls *layouts) forget() error {
	ls.called = ls.called || len(onpatch.Before()) > 0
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
	ls.forgetObjects()
	return nil
}

// beforeTypeChange calls the functions registered with reload.BeforeTypeChange.
// They have layoutLimit together: a restart is better than a longer wait.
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
		return fmt.Errorf("the functions registered with reload.BeforeTypeChange did not return within %v", layoutLimit)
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
func (ls *layouts) forgetObjects() {
	var types []heap.Type
	kinds := map[heap.Type]int{}
	for i, c := range cacheTypes {
		if t := goloader.HostType("type:" + goloader.PathToPrefix(c.pkg) + "." + c.name); t != 0 {
			types = append(types, heap.Type(t))
			kinds[heap.Type(t)] = i
		}
	}
	if len(types) == 0 {
		return
	}
	vs := heap.Values(types, maxObjects)
	for _, name := range cacheVars {
		pkg, _, _ := strings.Cut(name, ".Config")
		p, t := variable(name), heap.Type(goloader.HostType("type:"+goloader.PathToPrefix(pkg)+".frozenConfig"))
		if p == 0 || t == 0 {
			continue
		}
		v := (*[2]unsafe.Pointer)(pointer(p))
		if at := v[0]; strings.HasPrefix(name, "github.com/modern-go/") && at != nil {
			vs = append(vs, heap.Value{Type: t, At: at})
		} else if at != nil && v[1] != nil && (*[2]uintptr)(at)[1] == goloader.HostType("type:*"+goloader.PathToPrefix(pkg)+".frozenConfig") { // an itab
			vs = append(vs, heap.Value{Type: t, At: v[1]})
		}
	}
	for _, v := range vs {
		if s := reflect.NewAt(typeAt(uintptr(v.Type)), v.At).Elem(); s.Kind() == reflect.Struct {
			cacheTypes[kinds[v.Type]].forget(ls, s)
		}
	}
}

// locked is for a struct with a lock, and either a map or an atomic.Value with
// a map that is never changed.
func locked(lock, cache string) func(*layouts, reflect.Value) {
	return func(_ *layouts, s reflect.Value) {
		lock, cache := s.FieldByName(lock), s.FieldByName(cache)
		if !lock.IsValid() || !cache.IsValid() {
			return
		}
		var mu interface {
			TryLock() bool
			Unlock()
		}
		switch p := lock.Addr().UnsafePointer(); lock.Type() {
		case reflect.TypeFor[sync.Mutex]():
			mu = (*sync.Mutex)(p)
		case reflect.TypeFor[sync.RWMutex]():
			mu = (*sync.RWMutex)(p)
		default:
			return
		}
		if !mu.TryLock() {
			return
		}
		defer mu.Unlock()
		at := cache.Addr().UnsafePointer()
		if cache.Kind() == reflect.Map {
			reflect.NewAt(cache.Type(), at).Elem().Clear()
		} else if cache.Type() == reflect.TypeFor[atomic.Value]() {
			a := (*atomic.Value)(at)
			if m := reflect.ValueOf(a.Load()); m.Kind() == reflect.Map {
				a.Store(reflect.MakeMap(m.Type()).Interface())
			}
		}
	}
}

// syncMapIn returns the sync.Map that a field of s points to, nil if it doesn't.
// The type there can also be a struct with nothing but a sync.Map.
func syncMapIn(s reflect.Value, field string) *sync.Map {
	f := s.FieldByName(field)
	if !f.IsValid() || f.Kind() != reflect.Pointer {
		return nil
	}
	t := f.Type().Elem()
	if t.Kind() == reflect.Struct && t.NumField() == 1 {
		t = t.Field(0).Type
	}
	if t != reflect.TypeFor[sync.Map]() {
		return nil
	}
	return (*sync.Map)(f.UnsafePointer())
}

// forgetGorm drops the schemas. The same map has prepared statements.
func forgetGorm(_ *layouts, s reflect.Value) {
	if m := syncMapIn(s, "cacheStore"); m != nil {
		m.Range(func(k, v any) bool {
			if t := reflect.TypeOf(v); t.Kind() == reflect.Pointer && t.Elem().PkgPath() == "gorm.io/gorm/schema" && t.Elem().Name() == "Schema" {
				m.Delete(k)
			}
			return true
		})
	}
}

func forgetJSONIterator(_ *layouts, s reflect.Value) {
	for _, name := range []string{"decoderCache", "encoderCache"} {
		if m := syncMapIn(s, name); m != nil {
			m.Clear()
		}
	}
}

// forgetReflect2 drops the changed types only: programs compare what is in this
// cache, and expect the same pointer for the same type.
func forgetReflect2(ls *layouts, s reflect.Value) {
	if m := syncMapIn(s, "cache"); m != nil {
		m.Range(func(k, _ any) bool {
			if t, ok := k.(uintptr); ok && ls.search.Concerns(heap.Type(t)) {
				m.Delete(k)
			}
			return true
		})
	}
}

// forgetTypeTable is for github.com/goccy/go-json from v0.11 on. It reads the
// table without a lock, so the entries are replaced with one write.
func forgetTypeTable(_ *layouts, s reflect.Value) {
	if f := s.FieldByName("entries"); f.IsValid() && f.Kind() == reflect.Slice && f.Len() > 0 {
		empty := reflect.MakeSlice(f.Type(), f.Len(), f.Len())
		atomic.StorePointer((*unsafe.Pointer)(f.Addr().UnsafePointer()), empty.UnsafePointer())
	}
}

// These mirror types of internal/sync, of which a sync.Map consists.
type (
	mapHead struct {
		inited, mu uint32
		_          uint32
		root       atomic.Pointer[mapNodes]
	}
	mapNodes struct {
		isEntry  bool
		dead     uint32
		mu       [2]uint32
		parent   unsafe.Pointer
		children [16]atomic.Pointer[mapNodes]
	}
	mapEntry struct {
		isEntry    bool
		overflow   atomic.Pointer[mapEntry]
		key, value any
	}
)

// mirrored reports whether a sync.Map is what the types above say.
var mirrored = sync.OnceValue(func() bool {
	m, ok := reflect.TypeFor[sync.Map]().FieldByName("m")
	if !ok || m.Type.Kind() != reflect.Struct {
		return false
	}
	root, ok := m.Type.FieldByName("root")
	if !ok || m.Offset != 0 || root.Offset != unsafe.Offsetof(mapHead{}.root) || root.Type.Kind() != reflect.Struct || root.Type.NumField() == 0 {
		return false
	}
	of := root.Type.Field(0).Type // [0]*T
	if of.Kind() != reflect.Array || of.Elem().Kind() != reflect.Pointer || of.Elem().Elem().Kind() != reflect.Struct {
		return false
	}
	nodes := of.Elem().Elem()
	children, ok := nodes.FieldByName("children")
	return ok && nodes.Size() == unsafe.Sizeof(mapNodes{}) && children.Offset == unsafe.Offsetof(mapNodes{}.children)
})

// entriesOf calls f with the entries of m.
func entriesOf(m *sync.Map, f func(*mapEntry)) {
	if !mirrored() {
		return
	}
	var visit func(*mapNodes)
	visit = func(n *mapNodes) {
		for i := range n.children {
			c := n.children[i].Load()
			if c == nil {
				continue
			}
			if !c.isEntry {
				visit(c)
				continue
			}
			for e := (*mapEntry)(unsafe.Pointer(c)); e != nil; e = e.overflow.Load() {
				f(e)
			}
		}
	}
	if root := (*mapHead)(unsafe.Pointer(m)).root.Load(); root != nil {
		visit(root)
	}
}

// registered returns where gob.Register has noted the changed types. That is
// only their names, which stay.
func (ls *layouts) registered() (at [][2]uintptr) {
	for _, name := range []string{"encoding/gob.nameToConcreteType", "encoding/gob.concreteTypeToName"} {
		m := syncMap(name)
		if m == nil {
			continue
		}
		entriesOf(m, func(e *mapEntry) {
			for _, v := range []any{e.key, e.value} {
				if t, ok := v.(reflect.Type); ok && ls.search.Concerns(heap.TypeOf(t)) {
					p := uintptr(unsafe.Pointer(e))
					at = append(at, [2]uintptr{p, p + 8})
				}
			}
		})
	}
	return at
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
