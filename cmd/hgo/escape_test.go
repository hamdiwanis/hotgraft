package main

import (
	"maps"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A function that has to be left, and whose signature changed as well, can only
// be left for good with its callers.
func TestLeave(t *testing.T) {
	r := &diff.Replaced{Funcs: map[string]string{"main.f": "main.f", "main.g": "main.g"}}
	callers := map[string]string{"main.a": "main.f", "main.b": "main.g"}
	for _, tc := range []struct{ left, want map[string]string }{
		{map[string]string{"main.f": "why"}, map[string]string{"main.f": "why", "main.a": "why", "main.b": "why"}},
		{map[string]string{"main.f": "why", "main.b": "b"}, map[string]string{"main.f": "why", "main.a": "why", "main.b": "b"}},
		{map[string]string{"main.x": "why"}, map[string]string{"main.x": "why"}},
		{nil, nil},
	} {
		req := proto.Request{Leave: callers, Left: maps.Clone(tc.left)}
		leave(&req, r)
		if !maps.Equal(req.Left, tc.want) {
			t.Errorf("%v: %v, want %v", tc.left, req.Left, tc.want)
		}
	}
}

// When hgo starts over, a package is compiled again if one it imports now
// keeps a pointer, although the API is the same.
func TestOutdated(t *testing.T) {
	dir := t.TempDir()
	object := func(name, body string) string {
		src, obj := filepath.Join(dir, name+".go"), filepath.Join(dir, name+".o")
		write(t, src, "package p\n\nvar kept []*int\n\n// "+name+"\nfunc F(p *int) int {\n"+body+"\n\treturn *p\n}\n")
		if out, err := exec.Command("go", "tool", "compile", "-p", "example.com/p", "-l", "-o", obj, src).CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return obj
	}
	looks, same, keeps := object("looks", ""), object("same", "\t*p++"), object("keeps", "\tkept = append(kept, p)")
	for _, tc := range []struct {
		was, now string
		want     bool
	}{
		{looks, looks, false},
		{looks, same, false},
		{looks, keeps, true},
		{keeps, looks, false},
	} {
		c := &compiled{deps: map[string]string{"example.com/p": tc.was}}
		if got := c.outdated(map[string]string{"example.com/p": tc.now, "example.com/q": "x"}); got != tc.want {
			t.Errorf("%s, then %s: %v, want %v", filepath.Base(tc.was), filepath.Base(tc.now), got, tc.want)
		}
	}
}
