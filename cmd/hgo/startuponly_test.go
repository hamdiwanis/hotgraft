package main

import (
	"path/filepath"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

func TestAtStartup(t *testing.T) {
	for _, tc := range []struct {
		funcs []string
		want  string
	}{
		{nil, ""},
		{[]string{"example.com/a%2eb/web.(*App).routes"}, "      web.(*App).routes is only called at startup: reload.OnPatch or hgo restart runs the new code\n"},
		{[]string{"main.load", "main.routes"}, "      main.load, main.routes are only called at startup: reload.OnPatch or hgo restart runs the new code\n"},
	} {
		if out := stderr(t, func() { atStartup(tc.funcs) }); out != tc.want {
			t.Errorf("%q: printed %q, want %q", tc.funcs, out, tc.want)
		}
	}
}

// Whatever is wrong with an object, the patch is in, and hgo goes on.
func TestStartupOnlyFails(t *testing.T) {
	s := &session{pkgPath: "main", dir: t.TempDir(), base: filepath.Join(t.TempDir(), "none.o")}
	r := &runner{sessions: map[string]*session{s.dir: s}}
	at := []proto.Frame{{Func: "main.main"}}
	edits := []edit{{&compiled{s: s}, &diff.Result{Changed: []string{"main.f"}}}}
	if got := r.startupOnly(edits, at); got != nil {
		t.Errorf("without an object: %q", got)
	}
	s.links = &diff.Links{} // and main.f is in none
	r.sessions["x"] = &session{pkgPath: "x", dir: "x"}
	if got := r.startupOnly(edits, at); got != nil {
		t.Errorf("without a caller: %q", got)
	}
	r.sessions["x"] = nil
	if got := r.startupOnly(edits, nil); got != nil {
		t.Errorf("without a place: %q", got)
	}
}
