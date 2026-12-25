package diff

import (
	"strings"
	"testing"
)

// TestBehind removes code that uses variables, in the ways in which old code can
// still get to it.
func TestBehind(t *testing.T) {
	const head = `package main

import "os"

type T struct{ n int }

var a, b = []int{1}, []int{2}

var keep []func() int

func main() { use(1); println(len(os.Args)) }

`
	for _, tc := range []struct{ name, before, after, want string }{
		{"body", "func use(n int) { println(a[0]) }", "func use(n int) { println(b[0]) }", ""}, // has a jump
		{"removed", "func use(n int) { get() }; func get() int { return a[0] }", "func use(n int) {}", "main.a"},
		{"removed method", "func use(n int) { T{n}.get() }; func (t T) get() int { return a[t.n] }", "func use(n int) {}", "main.a"},
		{"removed, with a closure", "func use(n int) { get() }; func get() int { return func() int { return a[0] }() }", "func use(n int) {}", "main.a"},
		{"removed, with another package's", "func use(n int) { get() }; func get() int { return len(os.Args) }", "func use(n int) {}", "os.Args"},
		{"removed, without variables", "func use(n int) { get(n) }; func get(n int) int { return n }", "func use(n int) {}", ""},
		{"not called any more", "func use(n int) { get() }; func get() int { return a[0] }", "func use(n int) {}; func get() int { return a[0] }", ""},
		{"closure", "func use(n int) { keep = append(keep, func() int { return a[0] }) }", "func use(n int) { keep = append(keep, func() int { return b[0] }) }", ""},
		{"closure is gone", "func use(n int) { keep = append(keep, func() int { return a[0] }) }", "func use(n int) { println(n) }", "main.a"},
		{"closure with other captures", "func use(n int) { keep = append(keep, func() int { return a[0] }) }", "func use(n int) { keep = append(keep, func() int { return b[n] }) }", "main.a"},
		// Only calls that the agent waits for lead there.
		{"another signature", "func use(n int) { get() }; func get() int { return a[0] }", "func use(n int) { get(n) }; func get(n int) int { return n }", ""},
		{"another signature, and removed", "func use(n int) { via() }; func via() int { return get() + a[0] }; func get() int { return a[0] }",
			"func use(n int) { get(n) }; func get(n int) int { return n }", ""},
	} {
		v := newProgram(t, head+tc.before).save(head + tc.after)
		if got := strings.Join(v.res.Behind, " "); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
		if len(v.replaced.Funcs) > 0 && (len(v.refused) > 0 || len(v.leave()) == 0) {
			t.Errorf("%s: refused %q, to leave %q", tc.name, v.refused, v.leave())
		}
	}
}
