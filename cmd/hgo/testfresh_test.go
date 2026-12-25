package main

import (
	"path/filepath"
	"slices"
	"testing"
)

// What go list says during a run counts, unless something was saved meanwhile.
func TestFreshTake(t *testing.T) {
	dir := t.TempDir()
	a, b, c := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "c")
	page := filepath.Join(c, "page.html")
	put := func(dir, text string) { write(t, filepath.Join(dir, "x.go"), "package x\n"+text) }
	for _, d := range []string{a, b, c} {
		put(d, "")
	}
	write(t, page, "1")
	age(t, dir)
	f := &freshTests{listing: listing{dirs: []string{a, b}}}

	f.begin()
	f.take(listing{}) // go list failed
	if !slices.Equal(f.dirs, []string{a, b}) || f.saved() {
		t.Errorf("no listing: watches %v, saved %v", f.dirs, f.saved())
	}
	// The go command read b while it was being written.
	put(b, "// new\n")
	f.take(listing{dirs: []string{a}})
	if !slices.Contains(f.dirs, b) || !f.saved() {
		t.Errorf("a save during the listing: watches %v, saved %v", f.dirs, f.saved())
	}
	age(t, dir)
	f.begin()
	f.take(listing{dirs: []string{b, c}, embed: []string{page}})
	if !slices.Equal(f.dirs, []string{b, c}) || f.saved() {
		t.Errorf("another package: watches %v, saved %v", f.dirs, f.saved())
	}
	write(t, page, "22")
	if !f.saved() {
		t.Error("a file that the new package embeds is not watched")
	}
	// Those that nobody watched yet may have changed since the run began.
	for name, save := range map[string]func(){"source": func() { put(c, "// new\n") }, "embedded file": func() { write(t, page, "333") }} {
		f.listing = listing{dirs: []string{a, b}}
		age(t, dir)
		f.begin()
		save()
		if f.saved() {
			t.Fatal("c is watched")
		}
		f.take(listing{dirs: []string{a, b, c}, embed: []string{page}})
		if !f.saved() {
			t.Errorf("%s: a save before the listing was missed", name)
		}
	}
}
