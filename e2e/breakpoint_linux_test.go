//go:build e2e && amd64

package e2e

import (
	"path/filepath"
	"testing"
)

// TestBeforeTypeChangeBreakpoint sets a breakpoint, as a debugger would, right
// after the program dropped its values for a new type. Refusing the patch would
// leave it without them, since reload.OnPatch isn't called then.
func TestBeforeTypeChangeBreakpoint(t *testing.T) {
	const module = "github.com/hamdiwanis/hotgraft"
	prog := func(fields string) map[string]string {
		return map[string]string{
			"go.mod": "module example.com/app\n\ngo 1.25\n\nrequire " + module + " v0.0.0\n\nreplace " + module + " => " + filepath.ToSlash(root) + "\n",
			"main.go": serve("\t\"reflect\"\n\t\"syscall\"\n\t\"unsafe\"\n\n\t\""+module+"/reload\"", "use()", "type T struct {\n"+fields+`}

func use() string { return get(&T{A: "x"}) }

func get(t *T) string { return t.A }

func init() {
	reload.BeforeTypeChange(func() {
		at := reflect.ValueOf(get).Pointer()
		page := unsafe.Slice((*byte)(unsafe.Pointer(at&^4095)), 8192)
		if err := syscall.Mprotect(page, syscall.PROT_READ|syscall.PROT_WRITE|syscall.PROT_EXEC); err != nil {
			panic(err)
		}
		for i := range uintptr(16) { // with -debug, the jump goes further in
			page[at&4095+i] = 0xCC
		}
	})
}
`),
		}
	}
	s := startFlags(t, prog("\tA string\n\tB int\n"), structFields)
	if got := s.Body("/"); got != "x\n" {
		t.Fatal(got)
	}
	step(t, s, "change", map[string]string{"main.go": prog("\tC int\n\tA string\n\tB int\n")["main.go"]}, Restart, "x")
	says(t, s, "and reload.BeforeTypeChange may have dropped values already")
}
