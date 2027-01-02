//go:build e2e

package e2e

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// TestStructFields changes the fields of a struct type that requests make and
// drop again.
func TestStructFields(t *testing.T) {
	prog := func(value, fields, store, more string) map[string]string {
		return map[string]string{
			"main.go": serve("\t\"example.com/app/api\"", value, more),
			"api/api.go": `package api

import (
	"encoding/json"

	"example.com/app/store"
)

type reply struct {
	OK    bool
	Users []store.User
	By    map[string]store.User
	First *store.User
	last  store.User
}

func Page() string {
	r := reply{OK: true, Users: store.All(), By: map[string]store.User{}}
	for _, u := range r.Users {
		r.By[u.Name] = u
	}
	r.First, r.last = &r.Users[0], r.Users[1]
	if any(r).(reply).last.Name != r.Users[1].Name {
		return "wrong"
	}
	data, err := json.Marshal(r)
	if err != nil {
		return err.Error()
	}
	return string(data)
}
`,
			"store/store.go": "package store\n\nimport (\n\t\"slices\"\n\t\"strings\"\n)\n\ntype User struct {\n" + fields + "}\n" + store + `
func All() []User {
	users := []User{newUser("bob"), newUser("ann")}
	slices.SortFunc(users, func(a, b User) int { return strings.Compare(a.Name, b.Name) })
	return users
}
`,
		}
	}
	page := func(ann, bob string) string {
		return "true " + `{"OK":true,"Users":[` + ann + "," + bob + `],"By":{"ann":` + ann + `,"bob":` + bob + `},"First":` + ann + "}"
	}
	const hits = "var hits int\n\nfunc hit() bool { hits++; return hits > 1 }\n"
	const v = "hit(), api.Page()"
	const plain = "\nfunc newUser(name string) User { return User{Name: name} }\n"
	s := startOne(t, prog(v, "\tName string\n\tAge int\n", plain, hits))
	if got := s.Body("/"); got != page(`{"Name":"ann","Age":0}`, `{"Name":"bob","Age":0}`)+"\n" {
		t.Fatal(got)
	}
	mail := "\nfunc newUser(name string) User { return User{Name: name, Mail: name + \"@example.com\", Age: 7} }\n"
	step(t, s, "new field", prog(v, "\tName string\n\tAge int\n\tMail string\n", mail, hits), Patched,
		page(`{"Name":"ann","Age":7,"Mail":"ann@example.com"}`, `{"Name":"bob","Age":7,"Mail":"bob@example.com"}`))
	step(t, s, "tags", prog(v, "\tName string `json:\"name\"`\n\tAge int `json:\"-\"`\n\tMail string `json:\"mail\"`\n", mail, hits), Patched,
		page(`{"name":"ann","mail":"ann@example.com"}`, `{"name":"bob","mail":"bob@example.com"}`))
	step(t, s, "another order", prog(v, "\tMail string\n\tName string\n\tAge int\n", mail, hits), Patched,
		page(`{"Mail":"ann@example.com","Name":"ann","Age":7}`, `{"Mail":"bob@example.com","Name":"bob","Age":7}`))
	step(t, s, "another type", prog(v, "\tMail []string\n\tName string\n\tAge int8\n", strings.Replace(mail, "name + \"@example.com\"", "[]string{name}", 1), hits), Patched,
		page(`{"Mail":["ann"],"Name":"ann","Age":7}`, `{"Mail":["bob"],"Name":"bob","Age":7}`))
	step(t, s, "removed", prog(v, "\tName string\n\tAge int\n", plain, hits), Patched, page(`{"Name":"ann","Age":0}`, `{"Name":"bob","Age":0}`))
	step(t, s, "embedded", prog(v, "\tAge int\n\tID\n", "\ntype ID struct{ Name string; N int }\n\nfunc newUser(name string) User { return User{ID: ID{name, 3}} }\n", hits), Patched,
		page(`{"Age":0,"Name":"ann","N":3}`, `{"Age":0,"Name":"bob","N":3}`))
	step(t, s, "method, and a type in that", prog(v, "\tAge int\n\tID\n", "\ntype ID struct{ Name string; N int; M string }\n\nfunc (id ID) with(m string) ID { id.M = m; return id }\n\nfunc newUser(name string) User { return User{ID: ID{Name: name, N: 3}.with(\"m\")} }\n", hits), Patched,
		page(`{"Age":0,"Name":"ann","N":3,"M":"m"}`, `{"Age":0,"Name":"bob","N":3,"M":"m"}`))
	if strings.Contains(s.Log(), "restarting") {
		t.Error("there was a restart")
	}

	s = startFlags(t, prog(v, "\tName string\n\tAge int\n", plain, hits), "-struct-fields=false")
	step(t, s, "turned off", prog(v, "\tName string\n\tAge int\n\tMail string\n", mail, hits), Restart,
		page(`{"Name":"ann","Age":7,"Mail":"ann@example.com"}`, `{"Name":"bob","Age":7,"Mail":"bob@example.com"}`))
}

// TestStructFieldsGeneric uses the type with generic code, of the program and of
// the standard library. What that has of it, closures too, is gone after each
// request.
func TestStructFieldsGeneric(t *testing.T) {
	prog := func(fields string) map[string]string {
		return map[string]string{"main.go": serve("\t\"iter\"\n\t\"maps\"\n\t\"slices\"", "use()", "type T struct {\n"+fields+`}

type Box[E any] struct {
	N int
	V E
}

func (b *Box[E]) Get() E { return b.V }

func filter[E any](seq iter.Seq[E], ok func(E) bool) iter.Seq[E] {
	return func(yield func(E) bool) {
		for e := range seq {
			if ok(e) && !yield(e) {
				return
			}
		}
	}
}

func second[E any](a, b E) E { return b }

func use() string {
	users := map[string]T{"ann": {A: "ann", B: 1}, "bob": {A: "bob", B: 2}, "cid": {A: "cid", B: 3}}
	out := ""
	if slices.Contains([]string{"ann"}, second(users["bob"], users["ann"]).A) {
		out = "2 "
	}
	for _, name := range slices.Sorted(maps.Keys(users)) {
		b := Box[T]{V: users[name]}
		out += b.Get().A
	}
	odd := slices.Collect(filter(maps.Values(users), func(t T) bool { return t.B%2 == 1 }))
	slices.SortFunc(odd, func(a, b T) int { return a.B - b.B })
	next, stop := iter.Pull(slices.Values(odd))
	defer stop()
	first, _ := next()
	return fmt.Sprintf("%s %+v %v", out, first, len(odd))
}
`)}
	}
	s := startOne(t, prog("\tA string\n\tB int\n"))
	if got := s.Body("/"); got != "2 annbobcid {A:ann B:1} 2\n" {
		t.Fatal(got)
	}
	step(t, s, "in front", prog("\tC []int\n\tA string\n\tB int\n"), Patched, "2 annbobcid {C:[] A:ann B:1} 2")
	step(t, s, "another order", prog("\tB int\n\tA string\n"), Patched, "2 annbobcid {B:1 A:ann} 2")
	step(t, s, "back", prog("\tA string\n\tB int\n"), Patched, "2 annbobcid {A:ann B:1} 2")
	if strings.Contains(s.Log(), "keep their old code") {
		t.Errorf("hgo tells about closures that are gone:\n%s", s.Log())
	}
}

// TestStructFieldsGenericType changes the fields of a type that is generic
// itself, of another package.
func TestStructFieldsGenericType(t *testing.T) {
	prog := func(fields, user, body string) map[string]string {
		return map[string]string{
			"lib.v1/lib.go": "package lib\n\ntype Page[E any] struct {\n" + fields + `}

func New[E any](es ...E) *Page[E] { return &Page[E]{Items: es, Next: 7} }

func (p *Page[E]) Len() int { return len(p.Items) }

func (p Page[E]) Empty() {}

func Wrap[E any](e E) any { return Outer[E]{Page: *New(e)} }

type Outer[E any] struct {
	Name string
	Page Page[E]
}
`,
			"main.go": serve("\t\"encoding/json\"\n\n\tlib \"example.com/app/lib.v1\"", "use()", "type User struct {\n"+user+`}

type Users struct {
	Page lib.Page[*User]
	By   string
}

var kept []any

func use() string {
	p := lib.New(User{Name: "ann"}, User{Name: "bob"})
	b, err := json.Marshal(p)
	u, _ := json.Marshal(Users{Page: *lib.New(&p.Items[1]), By: "x"})
	w, _ := json.Marshal(lib.Wrap("s"))
`+body+`	return fmt.Sprintf("%s %s %s %d %v", b, u, w, p.Len(), err)
}
`),
		}
	}
	const (
		first = "\tItems []E\n\tNext int\n"
		added = "\tItems []E\n\tC string `json:\"c\"`\n\tNext int\n"
		moved = "\tNext int\n\tItems []E\n"
		user  = "\tName string\n\tnote string\n"
		user2 = "\tID int\n\tName string\n\tnote string\n"
	)
	s := startOne(t, prog(first, user, ""))
	if got, want := s.Body("/"), `{"Items":[{"Name":"ann"},{"Name":"bob"}],"Next":7} {"Page":{"Items":[{"Name":"bob"}],"Next":7},"By":"x"} {"Name":"","Page":{"Items":["s"],"Next":7}} 2 <nil>`; got != want+"\n" {
		t.Fatal(got)
	}
	step(t, s, "added", prog(added, user, ""), Patched, `{"Items":[{"Name":"ann"},{"Name":"bob"}],"c":"","Next":7} {"Page":{"Items":[{"Name":"bob"}],"c":"","Next":7},"By":"x"} {"Name":"","Page":{"Items":["s"],"c":"","Next":7}} 2 <nil>`)
	step(t, s, "moved", prog(moved, user, ""), Patched, `{"Next":7,"Items":[{"Name":"ann"},{"Name":"bob"}]} {"Page":{"Next":7,"Items":[{"Name":"bob"}]},"By":"x"} {"Name":"","Page":{"Next":7,"Items":["s"]}} 2 <nil>`)
	step(t, s, "the argument", prog(moved, user2, ""), Patched, `{"Next":7,"Items":[{"ID":0,"Name":"ann"},{"ID":0,"Name":"bob"}]} {"Page":{"Next":7,"Items":[{"ID":0,"Name":"bob"}]},"By":"x"} {"Name":"","Page":{"Next":7,"Items":["s"]}} 2 <nil>`)
	step(t, s, "both", prog(first, user, ""), Patched, `{"Items":[{"Name":"ann"},{"Name":"bob"}],"Next":7} {"Page":{"Items":[{"Name":"bob"}],"Next":7},"By":"x"} {"Name":"","Page":{"Items":["s"],"Next":7}} 2 <nil>`)
	step(t, s, "keep one", prog(first, user, "\tif kept == nil {\n\t\tkept = append(kept, p)\n\t}\n"), Patched, `{"Items":[{"Name":"ann"},{"Name":"bob"}],"Next":7} {"Page":{"Items":[{"Name":"bob"}],"Next":7},"By":"x"} {"Name":"","Page":{"Items":["s"],"Next":7}} 2 <nil>`)
	step(t, s, "with one in use", prog(moved, user, "\tif kept == nil {\n\t\tkept = append(kept, p)\n\t}\n"), Restart, `{"Next":7,"Items":[{"Name":"ann"},{"Name":"bob"}]} {"Page":{"Next":7,"Items":[{"Name":"bob"}]},"By":"x"} {"Name":"","Page":{"Next":7,"Items":["s"]}} 2 <nil>`)
	says(t, s, "and a value of lib.Page[...] is in use")

	// The new code has no Page[int], but the program may.
	one := "\tkept = append(kept, lib.New(1))\n\tkept = nil\n"
	want := `{"Next":7,"Items":[{"Name":"ann"},{"Name":"bob"}]} {"Page":{"Next":7,"Items":[{"Name":"bob"}]},"By":"x"} {"Name":"","Page":{"Next":7,"Items":["s"]}} 2 <nil>`
	step(t, s, "another instance", prog(moved, user, one), Patched, want)
	step(t, s, "without it", prog(moved, user, ""), Patched, want)
	step(t, s, "change", prog(added, user, ""), Restart, strings.NewReplacer(`"Next":7,"Items":[{"Name":"ann"},{"Name":"bob"}]`, `"Items":[{"Name":"ann"},{"Name":"bob"}],"c":"","Next":7`, `"Next":7,"Items":[{"Name":"bob"}]`, `"Items":[{"Name":"bob"}],"c":"","Next":7`, `"Next":7,"Items":["s"]`, `"Items":["s"],"c":"","Next":7`).Replace(want))
	says(t, s, "and the new code no longer has lib.Page[int]")
}

// TestStructFieldsOnly has types with one field, a string or a slice.
func TestStructFieldsOnly(t *testing.T) {
	prog := func(name, reply string) map[string]string {
		return map[string]string{"main.go": serve("\t\"encoding/json\"", "get(r.URL.Path)",
			"type Name struct {\n"+name+"}\n\ntype Reply struct {\n"+reply+"}\n\nfunc get(path string) string {\n\treturn use(Name{A: path}, &Reply{Items: []string{path}}, Reply{Items: []string{path}})\n}\n\nfunc use(vs ...any) string {\n\tb, err := json.Marshal(vs)\n\treturn fmt.Sprint(string(b), err)\n}\n")}
	}
	s := startOne(t, prog("\tA string\n", "\tItems []string\n"))
	if got := s.Body("/"); got != `[{"A":"/"},{"Items":["/"]},{"Items":["/"]}]<nil>`+"\n" {
		t.Fatal(got)
	}
	step(t, s, "added", prog("\tB int\n\tA string\n", "\tN int\n\tItems []string\n"), Patched, `[{"B":0,"A":"/"},{"N":0,"Items":["/"]},{"N":0,"Items":["/"]}]<nil>`)
	step(t, s, "removed", prog("\tA string\n", "\tItems []string\n"), Patched, `[{"A":"/"},{"Items":["/"]},{"Items":["/"]}]<nil>`)
	step(t, s, "one", prog("\tA string\n", "\tItems []string\n\tN int\n"), Patched, `[{"A":"/"},{"Items":["/"],"N":0},{"Items":["/"],"N":0}]<nil>`)
}

// TestStructFieldsRestart has a case for each place where a value with the old
// fields can be, or what is known of them.
func TestStructFieldsRestart(t *testing.T) {
	const get = "func get() string { return T{A: \"x\"}.A }\n"
	for _, tc := range []struct{ name, imports, value, decls, why string }{
		{"on the heap", "", "len(kept)", "var kept = map[string]*T{}\n\nfunc init() { go func() { kept[\"a\"] = &T{A: \"x\"} }() }\n",
			"type changed: main.T, and a value of it is in use"},
		{"several", "", "len(kept)", "var kept []any\n\nfunc fill() { for range 5 { kept = append(kept, &T{A: \"x\"}) } }\n\nfunc init() { go fill() }\n",
			"type changed: main.T, and 5 values are in use, one is a value of it"},
		{"in a slice", "", "len(kept)", "var kept = make([][]T, 1)\n\nfunc init() { go func() { kept[0] = make([]T, 3) }() }\n",
			"type changed: main.T, and a value of it is in use"},
		{"in a map", "", "len(kept)", "var kept = map[int]T{}\n\nfunc init() { go func() { kept[0] = T{} }() }\n",
			"type changed: main.T, and a value of map[int]main.T is in use"},
		{"in another type", "", "len(kept)", "type U struct {\n\tn int\n\tt T\n}\n\nvar kept = make([]any, 1)\n\nfunc init() { go func() { kept[0] = &U{n: 1} }() }\n",
			"type changed: main.T, main.U, and a value of main.U is in use"},
		{"in a channel", "", "len(kept)", "var kept = make([]chan T, 1)\n\nfunc init() { go func() { kept[0] = make(chan T) }() }\n",
			"type changed: main.T, and a channel for it is in use"},
		{"captured", "", "len(kept)", "var kept = make([]func() string, 1)\n\nfunc keep(t T) { kept[0] = func() string { return t.A } }\n\nfunc init() { go keep(T{A: \"x\"}) }\n",
			"type changed: main.T, and a value of a closure that has one is in use"},
		{"captured by generic code", "", "len(kept)", "var kept = make([]func() any, 1)\n\nfunc keep[E any](e E) { kept[0] = func() any { return e } }\n\nfunc init() { go keep(T{A: \"x\"}) }\n",
			"type changed: main.T, and a value of a closure that has one is in use"},
		{"an iterator", "\t\"iter\"", "len(kept)", "var kept = make([]iter.Seq[*T], 1)\n\nfunc keep(ts []T) { kept[0] = pointers(ts) }\n\nfunc pointers[E any](es []E) iter.Seq[*E] {\n\treturn func(yield func(*E) bool) {\n\t\tfor i := range es {\n\t\t\tif !yield(&es[i]) {\n\t\t\t\treturn\n\t\t\t}\n\t\t}\n\t}\n}\n\nfunc init() { go keep(nil) }\n",
			"type changed: main.T, and a closure that is in use keeps its old code: main.pointers[...].func1"},
		{"a function value", "", "len(kept)", "var kept = make([]any, 1)\n\nfunc keep() { kept[0] = func(struct{ n int }) any { return new(T) } }\n\nfunc init() { go keep() }\n", "type changed: main.T, and closures keep their old code: main.keep"},
		{"on a stack", "\t\"time\"", "1", "func loop() {\n\tt := T{A: \"x\"}\n\tfor len(t.A) > 0 {\n\t\ttime.Sleep(time.Millisecond)\n\t}\n}\n\nfunc init() { go loop() }\n",
			"type changed: main.T, and main.loop, which uses it, is still running"},
		{"in a variable", "", "kept.A", "var kept T\n", "global changed type: main.kept"},
		{"in a variable from the start", "", "len(kept)", "var kept = []*T{{A: \"x\"}}\n",
			"type changed: main.T, and a package-level variable has one: main.kept"},
		{"constant", "", "len(kept)", "var kept []any\n\nfunc init() { go func() { kept = append(kept, T{A: \"x\"}) }() }\n",
			"type changed: main.T, and a constant one is in an interface: main.init.0.func1"},
		{"in an interface alone", "", "len(kept)", "type S struct{ N string }\n\nvar kept = map[int]any{}\n\nfunc init() { go func() { kept[1] = S{N: fmt.Sprint(&kept)} }() }\n",
			"type changed: main.S, main.T, and a value of main.S is in use"},
		{"with a method", "", "len(kept)", "type S struct{ N string }\n\nfunc (s S) String() string { return s.N }\n\nvar kept = map[int]fmt.Stringer{}\n\nfunc init() { go func() { kept[1] = S{N: fmt.Sprint(&kept)} }() }\n",
			"type changed: main.S, main.T, and the values are too small to find: main.S"},
		{"made by generic code", "", "len(kept)", twin + "func keep() { kept = append(kept, make1[T]()) }\n\nfunc init() { go keep(); go make1[Twin]() }\n", "and a value of "},
		{"in a generic type", "", "len(kept)", twin + "func keep() { kept = append(kept, box(T{})) }\n\nfunc init() { go keep(); go box(Twin{}) }\n", "and a value of "},
		{"captured by generic code with a twin", "", "len(kept)", twin + "func keep() { kept = append(kept, capture(T{})) }\n\nfunc init() { go keep(); go capture(Twin{}) }\n", "type changed: main.T, and "},
		{"small", "", "len(kept)", "type S struct{ n int }\n\nvar kept []any\n\nfunc init() { go func() { kept = append(kept, &S{1}) }() }\n",
			"type changed: main.S, main.T, and the values are too small to find: main.S"},
		{"outside the heap", "\t\"unsafe\"", "raw().B", "var memory [8]uint64\n\nfunc raw() *T { return (*T)(unsafe.Pointer(&memory)) }\n",
			"type changed: main.T, and one that is made with unsafe may be outside the heap: main.T"},
		{"noted", "\t\"reflect\"", "len(kept)", "var kept = map[reflect.Type]int{}\n\nfunc init() { go func() { kept[reflect.TypeFor[T]()] = reflect.TypeFor[T]().NumField() }() }\n",
			"type changed: main.T, and a package may have noted its fields in a value of type map.group[reflect.Type]int"},
		{"noted for a nil pointer", "", "len(kept)", "var kept = map[any]int{}\n\nfunc init() { go func() { kept[(*T)(nil)] = 2 }() }\n",
			"type changed: main.T, and a package may have noted its fields in a value of type map.group[interface {}]int"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := "type T struct {\n\tA string\n\tB int\n}\n\n" + get + tc.decls
			after := strings.NewReplacer("\tB int\n", "\tB int\n\tC string\n", "struct{ n int }", "struct{ n, m int }", "struct{ N string }", "struct{ N, M string }", "&S{1}", "&S{1, 2}").Replace(before)
			s := startOne(t, map[string]string{"main.go": serve(tc.imports, "get()"+", "+tc.value, before)})
			page := strings.TrimSuffix(s.Body("/"), "\n")
			step(t, s, "change", map[string]string{"main.go": serve(tc.imports, "get()"+", "+tc.value, after)}, Restart, page)
			if !strings.Contains(s.Log(), tc.why) {
				t.Errorf("hgo did not say %q:\n%s", tc.why, s.Log())
			}
			// What restarted the program is no obstacle for the tag of a type
			// that nothing asked about.
			if tc.name == "on the heap" {
				step(t, s, "tag", map[string]string{"main.go": serve(tc.imports, "get()"+", "+tc.value, strings.Replace(after, "\tB int\n", "\tB int `x:\"y\"`\n", 1))}, Patched, page)
			}
		})
	}
}

// TestStructFieldsEarlier: what earlier code did counts too, and what ran
// before the agent was there.
func TestStructFieldsEarlier(t *testing.T) {
	prog := func(fields, lib, loop string) map[string]string {
		return map[string]string{
			"main.go":    serve("\t\"example.com/app/lib\"\n\t\"time\"", "lib.Get()", "func loop() {\n"+loop+"}\n\nfunc init() { go loop() }\n"),
			"lib/lib.go": "package lib\n\ntype T struct {\n" + fields + "}\n\nvar Kept []any\n\nfunc New() *T { return &T{A: \"x\"} }\n\nfunc Get() string { return New().A }\n" + lib,
		}
	}
	const one, two = "\tA string\n\tB int\n", "\tC, A string\n\tB int\n"
	const wait = "\tfor {\n\t\ttime.Sleep(time.Millisecond)\n\t}\n"
	t.Run("old code", func(t *testing.T) {
		t.Parallel()
		s := startOne(t, prog(one, "", "\tt := *lib.New()\n\tfor len(t.A) > 0 {\n\t\ttime.Sleep(time.Millisecond)\n\t}\n"))
		time.Sleep(10 * time.Millisecond)
		step(t, s, "the loop no longer uses it", prog(one, "", "\t_ = lib.Get\n"+wait), Patched, "x")
		step(t, s, "change", prog(two, "", "\t_ = lib.Get\n"+wait), Restart, "x")
		says(t, s, "type changed: lib.T, and main.loop, which uses it, is still running")
	})
	t.Run("init", func(t *testing.T) {
		t.Parallel()
		init := "\nfunc init() { Kept = append(Kept, New()) }\n"
		s := startOne(t, prog(one, init, wait))
		step(t, s, "change", prog(two, init, wait), Restart, "x")
		says(t, s, "type changed: lib.T, and the init of example.com/app/lib may have made values before hotgraft was there")
	})
	t.Run("constant", func(t *testing.T) {
		t.Parallel()
		add := "\nfunc Add() { Kept = append(Kept, T{A: \"x\"}) }\n"
		less := "\nfunc Add() {}\n"
		s := startOne(t, prog(one, add, "\tlib.Add()\n"+wait))
		step(t, s, "no longer added", prog(one, less, "\tlib.Add()\n"+wait), Patched, "x")
		step(t, s, "change", prog(two, less, "\tlib.Add()\n"+wait), Restart, "x")
		says(t, s, "type changed: lib.T, and an earlier version of lib may have put a constant one into an interface")
	})
	t.Run("closure", func(t *testing.T) {
		t.Parallel()
		keep := func(n, use string) string {
			return "\nvar f func() any\n\nfunc Keep() {\n\tn := " + n + "\n\tf = func() any { Kept = nil; " + use + "; return New() }\n}\n"
		}
		s := startOne(t, prog(one, keep("len(Kept)", "n++"), "\tlib.Keep()\n"+wait))
		step(t, s, "captures something else", prog(one, keep("string(rune(len(Kept)))", "n += n"), "\tlib.Keep()\n"+wait), Patched, "x")
		step(t, s, "change", prog(two, keep("string(rune(len(Kept)))", "n += n"), "\tlib.Keep()\n"+wait), Restart, "x")
		says(t, s, "type changed: lib.T, and a closure that is in use keeps its old code: example.com/app/lib.Keep.func1")
	})
	t.Run("unsafe", func(t *testing.T) {
		t.Parallel()
		raw := func(imports, value string) map[string]string {
			files := prog(one, "\nvar memory [8]uint64\n\nvar raw *T\n\nfunc Raw() { raw = "+value+" }\n", "\tlib.Raw()\n"+wait)
			files["lib/lib.go"] = strings.Replace(files["lib/lib.go"], "package lib\n", "package lib\n"+imports, 1)
			return files
		}
		s := startOne(t, raw("\nimport \"unsafe\"\n", "(*T)(unsafe.Pointer(&memory))"))
		step(t, s, "no longer made", raw("", "nil"), Patched, "x")
		files := raw("", "nil")
		files["lib/lib.go"] = strings.Replace(files["lib/lib.go"], one, two, 1)
		step(t, s, "change", files, Restart, "x")
		says(t, s, "type changed: lib.T, and an earlier version of lib may have made one with unsafe, outside the heap")
	})
	t.Run("unsafe, by another name", func(t *testing.T) {
		t.Parallel()
		// Only a.go mentions T, and it has no unsafe.
		raw := func(fields, imports, value string) map[string]string {
			files := prog(fields, "\nfunc Raw() { Keep() }\n", "\tlib.Raw()\n"+wait)
			files["lib/a.go"] = "package lib\n\ntype Alias = T\n"
			files["lib/b.go"] = "package lib\n" + imports + "\nvar memory [8]uint64\n\nvar raw *Alias\n\nfunc Keep() { raw = " + value + " }\n"
			return files
		}
		s := startOne(t, raw(one, "\nimport \"unsafe\"\n", "(*Alias)(unsafe.Pointer(&memory))"))
		step(t, s, "no longer made", raw(one, "", "nil"), Patched, "x")
		step(t, s, "change", raw(two, "", "nil"), Restart, "x")
		says(t, s, "type changed: lib.T, and an earlier version of lib may have made one with unsafe, outside the heap")
	})
	t.Run("variable", func(t *testing.T) {
		t.Parallel()
		s := startOne(t, prog(one, "\nvar limit = 3\n\nvar first = &T{A: \"y\"}\n\nfunc Use() any { return first.A[:limit] }\n", wait))
		step(t, s, "a number is gone", prog(one, "\nvar first = &T{A: \"y\"}\n\nfunc Use() any { return first.A }\n", wait), Patched, "x")
		step(t, s, "it is gone", prog(one, "\nfunc Use() any { return nil }\n", wait), Patched, "x")
		step(t, s, "change", prog(two, "\nfunc Use() any { return nil }\n", wait), Restart, "x")
		says(t, s, "type changed: lib.T, and a variable that is gone may have had one: lib.first\n")
	})
	t.Run("signature", func(t *testing.T) {
		t.Parallel()
		s := startOne(t, prog(one, "\nfunc F(t T) string { return t.A }\n", wait))
		files := prog(two, "\nfunc F(t T, n int) T { t.C += \"c\"; t.B += n; return t }\n", wait)
		files["main.go"] = strings.Replace(files["main.go"], "lib.Get()", "lib.F(*lib.New(), 3)", 1)
		step(t, s, "with a signature", files, Patched, "{c x 3}")
		files = prog(one, "\nfunc F(t T, n int) T { t.B += n; return t }\n", wait)
		files["main.go"] = strings.Replace(files["main.go"], "lib.Get()", "lib.F(*lib.New(), 3)", 1)
		step(t, s, "in the signature", files, Patched, "{x 3}")
	})
}

// TestStructFieldsBusy changes a type while requests use it. Each save patches
// or restarts, and no answer mixes the two.
func TestStructFieldsBusy(t *testing.T) {
	prog := func(fields, make string) map[string]string {
		return map[string]string{"main.go": serve("\t\"encoding/json\"\n\t\"slices\"", "page()", `
type item struct {
`+fields+`}

func page() string {
	byName := map[string]*item{}
	var all []item
	for i := range 50 {
		v := `+make+`
		all = append(all, v)
		byName[v.Name] = &all[i]
	}
	slices.Reverse(all)
	data, _ := json.Marshal(all)
	var back []item
	if err := json.Unmarshal(data, &back); err != nil || !slices.Equal(back, all) || len(byName) != 50 {
		return "wrong"
	}
	return "ok"
}
`)}
	}
	versions := []map[string]string{
		prog("\tName string\n\tN int\n", `item{Name: fmt.Sprint("n", i), N: i}`),
		prog("\tN int\n\tMore [3]string\n\tName string\n", `item{Name: fmt.Sprint("n", i), N: i, More: [3]string{"a", "b", fmt.Sprint(i)}}`),
		prog("\tName string\n\tP bool\n", `item{Name: fmt.Sprint("n", i), P: i%2 == 0}`),
	}
	s := startOne(t, versions[0])
	stop := make(chan bool)
	var wg sync.WaitGroup
	var mu sync.Mutex
	bad, restart, n := map[string]int{}, false, 0
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				// While one is being answered, there is a value.
				time.Sleep(20 * time.Millisecond)
				code, _, body := s.Get("/")
				mu.Lock()
				if n++; code != 0 && body != "ok\n" { // 0: restarted
					bad[body]++
				}
				mu.Unlock()
			}
		}()
	}
	patched := 0
	for i := 1; i <= 12; i++ {
		save(t, s, versions[i%3])
		switch v, detail := s.Verdict(); v {
		case Patched:
			patched++
		case Restart:
			restart = true
		default:
			t.Fatalf("change %d: %s %s", i, v, detail)
		}
	}
	close(stop)
	wg.Wait()
	if len(bad) > 0 {
		t.Errorf("wrong answers: %v", bad)
	}
	if patched == 0 {
		t.Error("nothing was patched")
	}
	t.Logf("%d requests, %d of 12 changes patched, restarts: %v", n, patched, restart)
}

// TestStructFieldsTests: under hgo test, nothing of a run is left.
func TestStructFieldsTests(t *testing.T) {
	prog := func(fields, value string) map[string]string {
		return map[string]string{
			"go.mod": "module example.com/app\n\ngo 1.25\n",
			"a.go":   "package app\n\ntype T struct {\n" + fields + "}\n\nfunc New() *T { return &T{A: \"a\"} }\n",
			"a_test.go": "package app\n\nimport (\n\t\"encoding/json\"\n\t\"testing\"\n)\n\nfunc TestNew(t *testing.T) {\n\tdata, _ := json.Marshal(New())\n\tif got := string(data); got != `" +
				value + "` {\n\t\tt.Error(got)\n\t}\n}\n",
		}
	}
	s := startTests(t, prog("\tA string\n\tB int\n", `{"A":"a","B":0}`))
	s.until("^ok")
	s.run("new field", prog("\tA string\n\tB int\n\tC bool\n", `{"A":"a","B":0,"C":false}`), true, "patched", "!ending the tests")
	s.run("tag", prog("\tA string `json:\"x\"`\n\tB int\n\tC bool\n", `{"x":"a","B":0,"C":false}`), true, "patched", "!ending the tests")
}

// twin has a type with the same fields as T, which the compiler has the same
// generic code for, and keeps them when T changes.
const twin = `var kept []any

type Twin struct{ A string; B int }

type Box[E any] struct {
	n int
	e E
}

func make1[E any]() any { return new(E) }

func box[E any](e E) any { return &Box[E]{e: e} }

func capture[E any](e E) any { return func() *E { return &e } }

`

func says(t *testing.T, s *Session, why string) {
	t.Helper()
	if !strings.Contains(s.Log(), why) {
		t.Errorf("hgo did not say %q:\n%s", why, s.Log())
	}
}

// TestStructFieldsNewVariable adds a variable of the type in the save that
// changes it. The garbage collector has to know where the new fields are.
func TestStructFieldsNewVariable(t *testing.T) {
	prog := func(fields, vars, body string) map[string]string {
		return map[string]string{"main.go": serve("\t\"runtime\"\n\t\"strings\"", "get()", `
type T struct {
`+fields+`}

`+vars+`
func get() string {
	t := &T{N: 1}
	runtime.GC()
	`+body+`
	return strings.Repeat("x", t.N)
}
`)}
	}
	const check = `last.S, list[1].S = strings.Repeat("a", 100), strings.Repeat("b", 100)
	for range 3 {
		runtime.GC()
		for range 1000 {
			_ = strings.Repeat("-", 100)
		}
	}
	if last.S != strings.Repeat("a", 100) || list[1].S != strings.Repeat("b", 100) {
		return "lost " + last.S + " " + list[1].S
	}`
	s := startOne(t, prog("\tN, O, P int\n", "", ""))
	step(t, s, "new variables", prog("\tN, O, P int\n\tS string\n", "var last T\n\nvar list [2]T\n", check), Patched, "x")
}

// TestStructFieldsInit changes a type in a save with code that has to be
// initialized before the rest of it is live. The type has the old fields then.
func TestStructFieldsInit(t *testing.T) {
	prog := func(fields, init, more string) map[string]string {
		out := map[string]string{
			"main.go": serve("\t\"example.com/app/lib\"", "lib.Get()", ""),
			"lib/lib.go": `package lib

import (
	"encoding/json"
	"errors"
	"fmt"
)

var Err = errors.New("first")

var _, _ = json.Marshal, fmt.Errorf

type T struct {
	A string
	B int
` + fields + `}

type Box struct{ In *T }

var limit = 3

func Limit() int { return limit }

func Get() string {
	b, err := json.Marshal(Box{&T{A: "a"}})
	return string(b) + fmt.Sprint(err, Limit())
}
` + init,
		}
		if more != "" {
			out["more/more.go"] = more
			out["main.go"] = serve("\t\"example.com/app/lib\"\n\t\"example.com/app/more\"", "lib.Get() + more.Err.Error()", "")
		}
		return out
	}
	const old = `{"In":{"A":"a","B":0}}<nil> 3`
	const now = `{"In":{"A":"a","B":0,"C":0}}<nil> 3`
	start := func(t *testing.T) *Session {
		s := startOne(t, prog("", "", ""))
		if got := s.Body("/"); got != old+"\n" {
			t.Fatal(got)
		}
		return s
	}
	const field = "\tC int\n"
	t.Run("changed value", func(t *testing.T) {
		late := func(text string) string { return "\nvar errLate = errors.New(fmt.Sprint(`" + text + "`))\n" }
		s := startOne(t, prog("", late("late"), ""))
		step(t, s, "the value alone", prog("", late("too late"), ""), Patched, old)
		step(t, s, "with a field", prog(field, late("late"), ""), Restart, now)
		because(t, s, "types change in the same save")
	})
	t.Run("new error", func(t *testing.T) {
		s := start(t)
		step(t, s, "variables", prog(field, "\nvar ErrLate = fmt.Errorf(\"late: %w, %v\", Err, map[string][]int{\"x\": {1}})\n", ""), Restart, now)
		because(t, s, "type changed: lib.T, and new code that has to be initialized before uses example.com/app/lib.Err")
		s = start(t)
		step(t, s, "variables", prog(field, "\nvar ErrLate = fmt.Errorf(\"late: %v\", map[string][]int{\"x\": {1}})\n", ""), Patched, now)
		step(t, s, "a package", prog("", "\nvar ErrLate = fmt.Errorf(\"late: %v\", map[string][]int{\"x\": {1}})\n", "package more\n\nimport \"errors\"\n\nvar Err = errors.New(\" more\")\n"), Patched, old+" more")
	})
	for _, tc := range []struct{ name, init, more, uses string }{
		{"a value", "\nvar Zero = new(T)\n", "", "example.com/app/lib.T"},
		{"reflect", "\nvar Zero = json.Unmarshal([]byte(`{}`), new(Box))\n", "", "*example.com/app/lib.Box"},
		{"a package", "", "package more\n\nimport (\n\t\"errors\"\n\t\"fmt\"\n\n\t\"example.com/app/lib\"\n)\n\nvar Err = errors.New(fmt.Sprint(lib.Box{}))\n", "example.com/app/lib.Box"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := start(t)
			save(t, s, prog(field, tc.init, tc.more))
			if v, detail := s.Verdict(); v != Restart {
				t.Fatalf("%s %s, want a restart", v, detail)
			}
			because(t, s, "type changed: lib.T, and new code that has to be initialized before uses "+tc.uses)
		})
	}

	// Values stay as they are then, but the code would read the old tags.
	t.Run("tags", func(t *testing.T) {
		tagged := func(init string) map[string]string {
			files := prog("", init, "")
			files["lib/lib.go"] = strings.Replace(files["lib/lib.go"], "\tA string\n", "\tA string `json:\"x\"`\n", 1)
			return files
		}
		s := start(t)
		step(t, s, "a variable that has nothing to do with it", tagged("\nvar ErrLate = errors.New(\"late\")\n"), Patched, `{"In":{"x":"a","B":0}}<nil> 3`)
		s = start(t)
		step(t, s, "a variable made with one", tagged("\nvar Page, _ = json.Marshal(new(T))\n"), Restart, `{"In":{"x":"a","B":0}}<nil> 3`)
		because(t, s, "type changed: lib.T, and new code that has to be initialized before uses *example.com/app/lib.T")
		s = start(t)
		files := tagged("\nvar Tag = reflect.TypeFor[T]().Field(0).Tag\n")
		files["lib/lib.go"] = strings.Replace(files["lib/lib.go"], "import (", "import (\n\t\"reflect\"", 1)
		step(t, s, "a variable made with the type alone", files, Restart, `{"In":{"x":"a","B":0}}<nil> 3`)
		because(t, s, "type changed: lib.T, and new code that has to be initialized before uses ")
	})
}
