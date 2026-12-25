package reload

import (
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/onpatch"
)

func TestOnPatch(t *testing.T) {
	var got []string
	remove := OnPatch(func(p Patch) { got = append(p.Funcs, p.Vars...) })
	for _, f := range onpatch.All() {
		f(onpatch.Patch{Funcs: []string{"main.a", "main.b"}, Vars: []string{"main.c"}})
	}
	if !slices.Equal(got, []string{"main.a", "main.b", "main.c"}) {
		t.Errorf("called with %q", got)
	}
	remove()
	if n := len(onpatch.All()); n != 0 {
		t.Errorf("%d functions left", n)
	}
}

// A program that imports this package and is built without hgo must not get
// the agent or its loader.
func TestDeps(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	const module = "github.com/hamdiwanis/hotgraft/"
	if got, want := strings.Fields(string(out)), []string{module + "internal/onpatch", module + "reload"}; !slices.Equal(got, want) {
		t.Errorf("depends on %v, want %v and the standard library", got, want)
	}
}
