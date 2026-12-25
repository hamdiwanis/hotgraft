package diff

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// What importers know about the functions of a package.
func TestExported(t *testing.T) {
	const src = `package lib

type T struct{ n int; next *T }

type S struct{}

var kept, Kept *T

func (s *S) Method(p *T) int { return p.n }
func (s S) Value(p *T, f func() *T) (r *T) { return r }
func Use(p *T) int { return p.n }
func use(p *T) int { return p.n }
func hidden(p *T) { println(p) }
func New() *T { return new(T) }
func Content(p *T) { kept = p.next }
func Generic[E any](p *E) { use(kept) }
`
	dir := t.TempDir()
	export := func(name, src string) []byte {
		data, err := os.ReadFile(compilePkg(t, dir, name, "x/lib", src).File)
		if err != nil {
			t.Fatal(err)
		}
		_, data, _ = bytes.Cut(data, []byte("__.PKGDEF"))
		data, _, _ = bytes.Cut(data, []byte("_go_.o")) // the next file
		return data
	}
	old := export("old", src)
	for i, tc := range []struct {
		old, new string
		want     bool
	}{
		{"", "", false},
		{"func New()", "func Another(p *T) { kept = p }\n\nfunc New()", false},
		{"func New()", "var aa, bb = 1, \"another string\"\n\nfunc aaa(p *T) *T { return p }\n\nfunc New()", false},
		{"func use(p *T) int { ", "func use(p *T) int { kept = p; ", true}, // through Generic
		{"func hidden(p *T) { ", "func hidden(p *T) { kept = p; ", false},
		{"func Use(p *T) int { ", "func Use(p *T) int { println(p.n); ", false},
		{"func Use(p *T) int { ", "func Use(p *T) int { p.n = 1; ", false},
		{"func Use(p *T) int { ", "func Use(p *T) int { kept = p.next; ", true},
		{"func Use(p *T) int { ", "func Use(p *T) int { kept = p; ", true},
		{"{ return p.n }", "{ kept = p; return p.n }", true}, // Method
		{"(s *S) Method(p *T) int { ", "(s *S) Method(p *T) int { x := any(s); println(x); ", false},
		{"return r }", "return p }", true},
		{"return r }", "return p.next }", true},
		{"return r }", "return f() }", true},
		{"return r }", "return kept }", false},
		{"kept = p.next }", "kept = p }", true},
		{"kept = p.next }", "kept = p.next.next }", false},
		{"kept = p.next }", "}", false},
	} {
		new := export("new", strings.Replace(src, tc.old, tc.new, 1))
		if got := Weaker(old, new); got != tc.want {
			t.Errorf("%d: %q: %v", i, tc.new, got)
		}
	}
	if n, err := readNotes(old); err != nil || n["x/lib.Use"].numbers == nil || n["x/lib.S"].numbers == nil {
		t.Errorf("notes = %v, %v", n, err)
	}
	for n := range len(old) - 100 {
		if !Weaker(old, old[:n]) {
			t.Fatalf("not careful about %d of %d bytes", n, len(old))
		}
	}
}
