package main

import (
	"slices"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

func TestRefusals(t *testing.T) {
	got := refusals([]diff.Refusal{
		{Func: "example.com/app/lib.F", Why: "which %s uses as a value", By: []string{"example.com/app.(*T).Run.func1"}},
		{Func: "example.com/app/lib.F", Why: "called by %s, which is still running", By: []string{"main.main"}},
		{Func: "main.G", Why: "which is generic"},
		{Func: "main.H", Why: "which the interface %s has", By: []string{"interface { M() }"}},
	})
	want := []string{
		"signature changed: lib.F, which app.(*T).Run.func1 uses as a value",
		"signature changed: main.G, which is generic",
		"signature changed: main.H, which the interface interface { M() } has",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	s := stillRunning(proto.Request{Leave: map[string]string{"main.loop.func1.gowrap1": "main.F"}}, &proto.Response{Running: "main.loop.func1.gowrap1"})
	if want := "signature changed: main.F, called by main.loop.func1, which is still running"; s != want {
		t.Errorf("got %q, want %q", s, want)
	}
}

// A replaced method can be reached through every interface that any versions of
// the type's methods implement, and by name.
func TestReaches(t *testing.T) {
	m := typeMethods{replaced: map[string]bool{"Close": true, "example.com/app.run": true}, types: map[string]map[string]bool{}}
	m.add(diff.Methods{"Close": "func()", "Read": "func([]uint8) (int, error)", "example.com/app.run": "func()"},
		diff.Methods{"Close": "func() error", "Read": "func([]uint8) (int, error)", "example.com/app.run": "func(int)"})
	closer, reader := diff.Methods{"Close": "func() error"}, diff.Methods{"Read": "func([]uint8) (int, error)"}
	for _, tc := range []struct {
		name  string
		c     dynamicCode
		f     string
		reach string
	}{
		{"nothing", dynamicCode{all: true}, "", ""},
		{"another interface", dynamicCode{all: true, interfaces: map[string]diff.Methods{"io.Reader": reader}}, "", ""},
		{"a method of the interface is missing", dynamicCode{all: true, interfaces: map[string]diff.Methods{"X": {"Close": "func()", "Y": "func()"}}}, "", ""},
		{"of another type", dynamicCode{all: true, interfaces: map[string]diff.Methods{"X": {"Close": "func(int)"}}}, "", ""},
		{"new version", dynamicCode{all: true, interfaces: map[string]diff.Methods{"io.Closer": closer}}, "main.(*T).Close", "which is a method of io.Closer"},
		{"old version", dynamicCode{all: true, interfaces: map[string]diff.Methods{"X": {"Close": "func()"}}}, "main.(*T).Close", "which is a method of X"},
		{"unexported", dynamicCode{all: true, interfaces: map[string]diff.Methods{"app.runner": {"example.com/app.run": "func(int)"}}}, "main.(*T).run", "which is a method of app.runner"},
		{"by any name", dynamicCode{all: true, byName: []string{"text/template.(*state).evalField"}}, "main.(*T).Close", "and text/template looks up methods by name"},
		{"by this name", dynamicCode{all: true, named: []string{"Close"}}, "main.(*T).Close", "and code looks it up by name"},
		{"by another name", dynamicCode{all: true, named: []string{"Open"}}, "", ""},
	} {
		if f, reach := tc.c.reaches("*main.T", m); f != tc.f || reach != tc.reach {
			t.Errorf("%s: %q %q, want %q %q", tc.name, f, reach, tc.f, tc.reach)
		}
	}
}
