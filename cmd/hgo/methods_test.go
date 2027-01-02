package main

import (
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

func TestImplements(t *testing.T) {
	const read = "func([]uint8) (int, error)"
	c := &dynamicCode{interfaces: map[string]diff.Methods{
		"fmt.Stringer":                    {"String": "func() string"},
		"runtime.stringer":                {"String": "func() string"},
		"example.com/app/internal/x.Name": {"String": "func() string"},
		"interface { Unwrap() error }":    {"Unwrap": "func() error"},
		"interface { Unwrap() []error }":  {"Unwrap": "func() []error"},
		"io.ReadCloser":                   {"Read": read, "Close": "func() error"},
		"example.com/app/store.runner":    {"example.com/app/store.run": "func()"},
	}}
	was := diff.Methods{"Read": read, "Get": "func() int"}
	for _, tc := range []struct{ name, typ, want string }{
		{"String", "func() string", "implements fmt.Stringer"},
		{"String", "func(int) string", ""},
		{"Unwrap", "func() error", "implements interface { Unwrap() error }"},
		{"Close", "func() error", "implements io.ReadCloser"},
		{"Close", "func()", ""},
		{"Total", "func() int", ""},
		{"example.com/app/store.run", "func()", "implements store.runner"},
		{"example.com/app/other.run", "func()", ""},
	} {
		now := maps.Clone(was)
		now[tc.name] = tc.typ
		added, removed := "", ""
		if tc.want != "" {
			added, removed = "now "+tc.want, "no longer "+tc.want
		}
		if got := c.implements(was, now); got != added {
			t.Errorf("with %s %s: %q, want %q", tc.name, tc.typ, got, added)
		}
		if got := c.implements(now, was); got != removed {
			t.Errorf("without %s %s: %q, want %q", tc.name, tc.typ, got, removed)
		}
	}
}

func TestLookedUp(t *testing.T) {
	unexported := diff.Methods{"example.com/app/store.run": "func()"}
	both := diff.Methods{"Total": "func() int", "example.com/app/store.run": "func()"}
	for _, tc := range []struct {
		name string
		code dynamicCode
		want string
	}{
		{"by nothing", dynamicCode{all: true, named: []string{"Other"}}, ""},
		{"by a template", dynamicCode{all: true, byName: []string{"text/template.(*state).evalField"}}, "text/template looks up methods by name"},
		{"by a fixed name", dynamicCode{all: true, named: []string{"Total"}}, "code looks it up by name"},
		{"by packages unknown to hgo patch", dynamicCode{}, "hgo patch can't tell who may look for it"},
	} {
		want := ""
		if tc.want != "" {
			want = "has a new method Total, and " + tc.want
		}
		if got := tc.code.lookedUp("has a new method", both); got != want {
			t.Errorf("%s: %q, want %q", tc.name, got, want)
		}
		if got := tc.code.lookedUp("has a new method", unexported); got != "" {
			t.Errorf("%s: an unexported method can't be looked up: %q", tc.name, got)
		}
	}
}

// The process keeps the descriptor that it has of a type: what counts is what is
// in there, however many saves ago that was.
func TestStaleMethods(t *testing.T) {
	const str, num = "func() string", "func() int"
	f := func(typ string) diff.Methods { return diff.Methods{"F": typ} }
	stringer, inter := map[string]diff.Methods{"app.Str": f(str)}, map[string]diff.Methods{"app.Int": f(num)}
	none := diff.Methods{}
	for _, tc := range []struct {
		name  string
		saves []diff.MethodSets
		code  map[string]diff.Methods
		want  string
	}{
		{"new", []diff.MethodSets{{Old: none, New: f(num)}}, inter, "method set changed: main.S now implements app.Int"},
		{"new, without the interface", []diff.MethodSets{{Old: none, New: f(num)}}, stringer, ""},
		{"gone and back", []diff.MethodSets{{Old: f(str), New: none}, {Old: none, New: f(str)}}, stringer, ""},
		{"back with another signature", []diff.MethodSets{{Old: f(str), New: none}, {Old: none, New: f(num)}},
			inter, "signature changed: main.S.F, which is a method of app.Int"},
		{"the interface it had", []diff.MethodSets{{Old: f(str), New: none}, {Old: none, New: f(num)}},
			stringer, "signature changed: main.S.F, which is a method of app.Str"},
		{"and gone again", []diff.MethodSets{{Old: f(str), New: none}, {Old: none, New: f(num)}, {Old: f(num), New: none}},
			stringer, "signature changed: main.S.F, which is a method of app.Str"},
		{"and no interface", []diff.MethodSets{{Old: f(str), New: none}, {Old: none, New: f(num)}}, nil, ""},
		{"another function", []diff.MethodSets{{Old: f(num), New: f(num), Moved: []string{"F"}}, {Old: f(num), New: diff.Methods{"F": num, "G": num}}},
			inter, "promoted method changed: main.S.F, which is a method of app.Int"},
	} {
		var m, late methodSets
		for i, s := range tc.saves {
			m.add(map[string]diff.MethodSets{"main.S": s})
			late.add(map[string]diff.MethodSets{"main.S": s})
			if i == len(tc.saves)-1 {
				late.came(nil)
			}
		}
		read := func() (*dynamicCode, error) { return &dynamicCode{interfaces: tc.code, all: true}, nil }
		has := func(methods diff.Methods) []string { return slices.Collect(maps.Keys(methods)) }
		if got, _, _ := m.types["main.S"].stale("main.S", has(tc.saves[0].Old), read); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		// A type that only comes to the process now is up to date.
		s := late.types["main.S"]
		if got, _, _ := s.stale("main.S", has(s.Now), read); got != "" {
			t.Errorf("%s, for a type the process did not have: %q", tc.name, got)
		}
	}
}

func TestPerType(t *testing.T) {
	got := perType(map[string]string{
		"*main.T": "method set changed: *main.T now implements fmt.Stringer",
		"main.T":  "method set changed: main.T now implements fmt.Stringer",
		"*main.S": "signature changed: main.(*S).F, which is a method of io.Closer",
		"main.S":  "signature changed: main.S.F, which is a method of io.Closer",
		"*main.U": "method set changed: *main.U now implements io.Writer",
		"main.U":  "method set changed: main.U now implements fmt.Stringer",
		"*main.V": "method set changed: *main.V now implements fmt.Stringer",
	})
	want := []string{
		"method set changed: *main.U now implements io.Writer",
		"method set changed: *main.V now implements fmt.Stringer",
		"signature changed: main.S.F, which is a method of io.Closer",
		"method set changed: main.T now implements fmt.Stringer",
		"method set changed: main.U now implements fmt.Stringer",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestInterfaces(t *testing.T) {
	for in, want := range map[string]string{
		"runtime.stringer": "runtime.stringer",
		"runtime.stringer io/fs.File example.com/a.b/c.D": "c.D, fs.File",
		"d.D c.C b.B a.A e.E":                             "a.A, b.B, c.C, 2 more",
	} {
		if got := interfaces(strings.Fields(in)); got != want {
			t.Errorf("interfaces(%s) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"*example.com/app/store.T":              "*store.T",
		"*example.com/app/store.Box[a.com/b.C]": "*store.Box[a.com/b.C]",
		"struct { *example.com/app/store.T }":   "struct { *example.com/app/store.T }",
	} {
		if got := shortType(in); got != want {
			t.Errorf("shortType(%s) = %q, want %q", in, got, want)
		}
	}
}

// What a save does to method sets counts only once it is patched in.
func TestMethodSetsWith(t *testing.T) {
	str, name := diff.Methods{"String": "func() string"}, diff.Methods{"Name": "func() string"}
	change := func(old, new diff.Methods) []edit {
		return []edit{{&compiled{}, &diff.Result{Methods: map[string]diff.MethodSets{"main.T": {Old: old, New: new}}}}}
	}
	var none methodSets
	first := none.with(change(diff.Methods{}, str))
	second := first.with(change(str, name))
	if len(none.types) != 0 || !maps.Equal(first.types["main.T"].Now, str) || len(first.types["main.T"].Had) != 1 {
		t.Errorf("a later save changed what was there: %v, %v", none, first)
	}
	if got := second.types["main.T"]; !maps.Equal(got.Now, name) || len(got.Had) != 2 {
		t.Errorf("got %v", got)
	}
}

// templatesOnly is a program in which only templates look methods up.
func templatesOnly() (*dynamicCode, error) { return &dynamicCode{templates: true, all: true}, nil }

// What the agent has to tell templates goes by the descriptor as well.
func TestStaleForTemplates(t *testing.T) {
	const str, num = "func() string", "func() int"
	type M = diff.Methods
	for _, tc := range []struct {
		name  string
		saves []diff.MethodSets
		want  proto.Lookups
	}{
		{"new", []diff.MethodSets{{Old: M{"F": str}, New: M{"F": str, "G": num, "main.h": num}}}, proto.Lookups{New: []string{"G"}}},
		{"gone", []diff.MethodSets{{Old: M{"F": str, "G": num, "main.h": num}, New: M{"F": str}}}, proto.Lookups{Gone: []string{"G"}}},
		{"another signature", []diff.MethodSets{{Old: M{"F": str}, New: M{"F": num}}}, proto.Lookups{New: []string{"F"}}},
		{"another function", []diff.MethodSets{{Old: M{"F": str}, New: M{"F": str}, Moved: []string{"F"}}}, proto.Lookups{New: []string{"F"}}},
		{"gone and back", []diff.MethodSets{{Old: M{"F": str}, New: M{}}, {Old: M{}, New: M{"F": str}}}, proto.Lookups{}},
		{"new and gone", []diff.MethodSets{{Old: M{}, New: M{"F": str}}, {Old: M{"F": str}, New: M{}}}, proto.Lookups{}},
		{"new, and then another", []diff.MethodSets{{Old: M{}, New: M{"F": str}}, {Old: M{"F": str}, New: M{"F": num, "G": num}}}, proto.Lookups{New: []string{"F", "G"}}},
	} {
		var m methodSets
		for _, s := range tc.saves {
			m.add(map[string]diff.MethodSets{"main.S": s})
		}
		why, got, err := m.types["main.S"].stale("main.S", slices.Collect(maps.Keys(tc.saves[0].Old)), templatesOnly)
		if why != "" || err != nil || !slices.Equal(got.New, tc.want.New) || !slices.Equal(got.Gone, tc.want.Gone) {
			t.Errorf("%s: %+v, %q, %v; want %+v", tc.name, got, why, err, tc.want)
		}
		// Nothing of that is for a program in which others look methods up.
		if len(tc.want.New)+len(tc.want.Gone) > 0 {
			if why, got, _ := m.types["main.S"].stale("main.S", slices.Collect(maps.Keys(tc.saves[0].Old)), func() (*dynamicCode, error) {
				return &dynamicCode{all: true}, nil
			}); why != "" || len(got.New)+len(got.Gone) > 0 {
				t.Errorf("%s, in a program without templates: %+v, %q", tc.name, got, why)
			}
		}
	}
}

func TestAnswers(t *testing.T) {
	type L = proto.Lookups
	f, g := L{New: []string{"F"}}, L{New: []string{"F", "G"}}
	m := methodSets{lookups: map[string]L{"*main.Known": f}, sent: map[string]bool{"*main.Sent": true, "main.f·1.T": true, "struct { main.T }": true}}
	for _, tc := range []struct {
		name, typ string
		l         L
		pointer   bool
		want      bool
	}{
		{"in the save", "*main.Sent", f, true, true},
		{"the agent has it", "*main.Known", f, true, true},
		{"the agent has another", "*main.Known", g, true, false},
		{"came when nothing could look for it", "*main.Early", f, true, false},
		{"gone", "*main.Early", L{Gone: []string{"F"}}, true, true},
		{"declared in a function", "main.f·1.T", f, true, false},
		{"no pointers to it", "struct { main.T }", f, false, false},
	} {
		if got := m.answers(tc.typ, tc.l, tc.pointer); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	for want, l := range map[string]L{
		"method set changed: *main.T has a new method G, and text/template looks up methods by name": {New: []string{"G"}, Gone: []string{"F"}},
		"method set changed: *main.T lost the method F, and text/template looks up methods by name":  {Gone: []string{"F"}},
	} {
		if got := unanswered("*main.T", l); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

// The agent is told what changes, and what may be another function by now.
func TestChangedLookups(t *testing.T) {
	type M = map[string]proto.Lookups
	f, g := proto.Lookups{New: []string{"F"}}, proto.Lookups{New: []string{"G"}}
	m := methodSets{lookups: M{"main.Same": f, "main.Sent": f, "main.Other": f, "main.Over": f}, sent: map[string]bool{"main.Sent": true}}
	now := M{"main.Same": f, "main.Sent": f, "main.Other": g, "main.New": f}
	m.change(now)
	if want := (M{"main.Sent": f, "main.Other": g, "main.New": f, "main.Over": {}}); !reflect.DeepEqual(m.changed, want) {
		t.Errorf("changed: %v, want %v", m.changed, want)
	}
	if !reflect.DeepEqual(m.lookups, now) {
		t.Errorf("the agent has %v, want %v", m.lookups, now)
	}
}

// A method whose signature changed must not be found as it was.
func TestAskedMethods(t *testing.T) {
	m := methodSets{
		types:   map[string]methodSet{"main.T": {Now: diff.Methods{"F": "func()", "G": "func()"}}},
		lookups: map[string]proto.Lookups{"main.T": {New: []string{"F"}, Gone: []string{"H"}}},
		has:     map[string][]string{"main.T": {"H", "I"}},
	}
	names := map[string]bool{"F": true, "G": true, "H": true, "I": true, "J": true, "main.k": true}
	if got, want := m.asked("main.T", names), []string{"G", "I"}; !slices.Equal(got, want) {
		t.Errorf("a template can find old versions of %v, want %v", got, want)
	}
	if got, want := m.asked("main.U", names), []string{"F", "G", "H", "I", "J"}; !slices.Equal(got, want) {
		t.Errorf("for a type nobody looked at: %v, want %v", got, want)
	}
}

func TestNamesOfLookups(t *testing.T) {
	edits := []edit{{d: &diff.Result{Added: []string{"main.(*T).G", "main.T.F", "main.other"}}}}
	for _, tc := range []struct {
		name    string
		methods map[string]proto.Lookups
		want    []string
	}{
		{"new", map[string]proto.Lookups{"*main.T": {New: []string{"F", "G"}}, "main.T": {New: []string{"F"}}}, []string{"main.(*T).G", "main.T.F"}},
		{"gone", map[string]proto.Lookups{"*main.T": {Gone: []string{"F"}}, "main.T": {Gone: []string{"F"}}}, []string{"main.T"}},
	} {
		if got := lookedUp(edits, tc.methods); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}
