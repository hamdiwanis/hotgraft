package agent

import (
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

// These tests patch in code that uses types of the program in ways the
// program itself does not.

// The compiler can read a string constant where it is, to compare it.
func TestApplyStringConstants(t *testing.T) {
	patch(t, "Greet", `return "hello " + name }`, `s := []struct{ v string }{7: {"string value"}}
	if s[7].v != "string value" {
		return fmt.Sprintf("%q is not %q", s[7].v, "string value")
	}
	return "equal"
}`)
	if got := testprog.Greet("x"); got != "equal" {
		t.Error(got)
	}
}
