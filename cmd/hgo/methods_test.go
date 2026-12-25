package main

import (
	"maps"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/diff"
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
	if len(none.types) != 0 || !maps.Equal(first.types["main.T"].Now, str) || !maps.Equal(first.types["main.T"].Seen, str) {
		t.Errorf("a later save changed what was there: %v, %v", none, first)
	}
	if got := second.types["main.T"]; !maps.Equal(got.Now, name) || len(got.Seen) != 2 {
		t.Errorf("got %v", got)
	}
}
