//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// TestNothingFreeNearby has a program that leaves no free memory within reach
// of its code. On macOS with amd64, the runtime does that to a program with
// large variables: its own reservations follow the program.
func TestNothingFreeNearby(t *testing.T) {
	prog := func(value, more string) map[string]string {
		return map[string]string{"main.go": serve(`
	"bufio"
	"reflect"
	"runtime"
	"strings"
	"syscall"
`, value, `
func init() {
	maps, err := os.Open("/proc/self/maps")
	if err != nil {
		panic(err)
	}
	defer maps.Close()
	page := uintptr(os.Getpagesize())
	at, end := page, reflect.ValueOf(runtime.GC).Pointer()+3<<30
	for lines := bufio.NewScanner(maps); lines.Scan() && at < end; {
		var from, to uintptr
		if _, err := fmt.Sscanf(lines.Text(), "%x-%x", &from, &to); err != nil {
			panic(err)
		}
		for from = min(from, end); at < from; at += page {
			const noReplace = 0x100000
			_, _, err := syscall.Syscall6(syscall.SYS_MMAP, at, from-at, syscall.PROT_NONE, syscall.MAP_PRIVATE|syscall.MAP_ANON|syscall.MAP_NORESERVE|noReplace, ^uintptr(0), 0)
			if err == 0 {
				break
			} else if err != syscall.EPERM && err != syscall.EACCES { // the lowest pages are for root
				panic(err)
			}
		}
		at = max(at, to)
	}
}

type pair struct{ words []string }

var kept = map[string]*pair{"a": {strings.Fields("x y")}}
`+more)}
	}
	s := startOne(t, prog(`len(kept)`, ""))
	step(t, s, "new data", prog(`len(kept), names(), len(made)`, `
var made = strings.Split("1 2 3", " ")

func names() (out []string) {
	for k, p := range kept {
		out = append(out, k+strings.Join(p.words, "-"))
	}
	runtime.GC()
	return out
}
`), Patched, "1 [ax-y] 3")
	step(t, s, "more", prog(`len(kept), names(), made`, `
var made = strings.Split("1 2 3", " ")

func names() (out []any) {
	for k, p := range kept {
		out = append(out, k, struct{ n int }{len(p.words)})
	}
	runtime.GC()
	return out
}
`), Patched, "1 [a {2}] [1 2 3]")
	if strings.Contains(s.Log(), "no free memory") {
		t.Error("nothing was free")
	}
}
