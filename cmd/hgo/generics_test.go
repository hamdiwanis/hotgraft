package main

import (
	"path/filepath"
	"slices"
	"testing"
)

// The program may still have values of a generic type that was deleted, or that
// its code does not use any more.
func TestGenericTypesStay(t *testing.T) {
	s := &session{instance: new(string), base: filepath.Join(t.TempDir(), "base.o")}
	s.types.add(genericTypes{"x/lib": {"G": "A, B", "H": "A"}, "x": {"M": "A"}})
	s.types.add(genericTypes{"x/lib": {"H": "A"}, "x": {}})
	if err := s.save(); err != nil {
		t.Fatal(err)
	}
	next := &session{instance: new(string), base: s.base} // of the next hgo patch
	next.load()
	pkgPath := func(importPath string) string {
		if importPath == "x" {
			return "main"
		}
		return importPath
	}
	now := genericTypes{"x/lib": {"G": "B, A", "H": "A", "New": "A"}, "x": {"M": "B"}, "x/new": {"N": "A"}}
	got, _ := next.types.changed(now, pkgPath, false)
	if want := []string{"type changed: main.M", "type changed: lib.G"}; !slices.Equal(got, want) {
		t.Errorf("changed = %q, want %q", got, want)
	}
}
