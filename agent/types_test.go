package agent

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

// These tests patch in code that uses types of the program in ways the
// program itself does not.

// Loading a variable of size zero must not move its type.
func TestApplyZeroSize(t *testing.T) {
	patch(t, "Greet", `return "hello " + name }`, `return show(&nothing) }

type Nothing struct{}

var nothing Nothing

func show(p *Nothing) string { return fmt.Sprintf("%T %v", *p, any(*p) == any(Nothing{})) }`)
	if got, want := testprog.Greet("x"), "testprog.Nothing true"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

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

// The object says which type of another package a variable has only if code
// uses the type too. The garbage collector has to know.
func TestApplyVariableOfOtherPackage(t *testing.T) {
	req := request(t, "Greet", `"errors"`, "\"errors\"\n\t\"strings\"", `return "hello " + name }`, `if kept == nil {
		kept = strings.NewReader(name)
	}
	return fmt.Sprint(kept.Size())
}

var kept *strings.Reader`)
	if resp := Apply(req); !resp.OK {
		if !strings.Contains(fmt.Sprint(resp.Unresolved), "type:strings.") {
			t.Fatalf("without the archive: %+v", resp)
		}
		as, err := exports()
		if err != nil {
			t.Fatal(err)
		}
		req.Archives = as
		apply(t, req)
	}
	t.Cleanup(func() { apply(t, request(t, "Greet")) })
	type reader struct { // of the same size
		p    *int
		n, m int
		i    int
	}
	var other []*reader
	for range 3 {
		if got := testprog.Greet("12345"); got != "5" {
			t.Fatalf("what the variable points to was freed: got %q, want 5", got)
		}
		runtime.GC()
		for range 100000 {
			other = append(other, &reader{n: 7, m: 7})
		}
	}
	runtime.KeepAlive(other)
}
