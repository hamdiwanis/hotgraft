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

// The linker leaves out methods that the program cannot call. A patch can.
func TestApplyPrunedMethods(t *testing.T) {
	in := &testprog.Invoice{Total: testprog.Money{Cents: 1234}, Lines: []testprog.Money{{Cents: 5}}}
	const old = "return fmt.Sprint(in.Total.Cents, len(in.Lines))"
	for _, tc := range []struct{ name, body, decls, want string }{
		{"called on a value", `return in.Total.String()`, "", "$12.34"},
		{"converted to an interface", `return fmt.Sprint(in.Total)`, "", "$12.34"},
		{"in a struct that is converted", `return fmt.Sprintf("%v", *in)`, "", "{$12.34 [$0.05]}"},
		{"not exported", `return fmt.Sprint(interface{ add(int16) uint8 }(&Money{}).add(3), any(&in.Total).(adder).add(0))`,
			"type adder interface{ add(int16) uint8 }", "1 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			patch(t, "Show", old+" }", tc.body+" }\n"+tc.decls)
			for range 3 {
				if got := testprog.Show(in); got != tc.want {
					t.Fatalf("got %q, want %q", got, tc.want)
				}
				runtime.GC()
			}
		})
	}
	// The method in the program's descriptor is one that patches change.
	patch(t, "Show", old, "return fmt.Sprint(in.Total)")
	patch(t, "Money.String", `"$%d.%02d"`, `"%d,%02d EUR"`)
	if got := testprog.Show(in); got != "12,34 EUR" {
		t.Errorf("after a patch of the method: %q", got)
	}
}

// Functions can declare types of the same name.
func TestApplyLocalTypes(t *testing.T) {
	first, _ := testprog.First(nil)
	second, _ := testprog.Second(nil)
	patch(t, "First Second", `"first "`, `"1st "`, `"second "`, `"2nd "`)
	newFirst, _ := testprog.First(nil)
	newSecond, _ := testprog.Second(nil)
	for _, v := range []any{first, newFirst} {
		if _, got := testprog.First(v); got != "1st 1" {
			t.Errorf("First does not know its row: %s", got)
		}
		if _, got := testprog.Second(v); got != "none" {
			t.Errorf("Second takes First's row for its own: %s", got)
		}
	}
	for _, v := range []any{second, newSecond} {
		if _, got := testprog.Second(v); got != "2nd 2" {
			t.Errorf("Second does not know its row: %s", got)
		}
		if _, got := testprog.First(v); got != "none" {
			t.Errorf("First takes Second's row for its own: %s", got)
		}
	}
	if first != newFirst || second != newSecond {
		t.Error("rows from before and after the patch differ")
	}
}

// A func type in a method table of a patch is the program's.
func TestApplyFuncTypes(t *testing.T) {
	patch(t, "CallHook", "// Values has", `type nop struct{}

func (*nop) Close()                 {}
func (*nop) Set(string) (err error) { return }

// Values has`, "func CallHook(h any) string {", "func CallHook(h any) string {\n\tvar c interface{ Close() } = &nop{}\n\tc.Close()")
	for i, want := range []string{"func()", "<nil>"} {
		if got := testprog.CallHook(testprog.Hooks[i]); got != want {
			t.Errorf("hook %d: %s, want %s", i, got, want)
		}
	}
}

// Every type of the program is found, whatever its name looks like.
func TestApplyTypeIdentity(t *testing.T) {
	want := len(testprog.Values)
	patch(t, "Known", "func Known(vs []any) (n int) { return n }", `func Known(vs []any) (n int) {
	add := func(oks ...bool) {
		for _, ok := range oks {
			if ok {
				n++
			}
		}
	}
	_, ok0 := vs[0].(chan (<-chan int))
	_, ok1 := vs[1].(chan<- chan int)
	_, ok2 := vs[2].(struct {
		meters `+"`unit:\"m\"`"+`
		b      string
	})
	_, ok3 := vs[3].(meters)
	_, ok4 := vs[4].(list[map[string]meters])
	_, ok5 := vs[5].([8]string)
	_, ok6 := vs[6].(func(...string) (int, error))
	_, ok7 := vs[7].(*interface{ hidden() })
	_, ok8 := vs[8].(map[struct{ a, b meters }]*list[meters])
	add(ok0, ok1, ok2, ok3, ok4, ok5, ok6, ok7, ok8)
	return n
}`)
	if got := testprog.Known(testprog.Values); got != want {
		t.Errorf("%d of %d types are the program's", got, want)
	}
}

// Comparing two interface values compares their itabs, so there can be only
// one for each pair of types.
func TestApplyItabs(t *testing.T) {
	sq := testprog.Square{Side: 2}
	if !testprog.Same(sq) {
		t.Fatal("before")
	}
	patch(t, "Same", "s, ok := v.(Shape); return ok && s != nil",
		"s, ok := v.(Shape); var w Shape = Square{2}; return ok && s == w && w.Area() == 4 && fmt.Sprint(w) == \"{2}\"")
	if !testprog.Same(sq) || testprog.Same(testprog.Square{Side: 3}) || testprog.Same(fmt.Stringer(nil)) {
		t.Error("equal values in an interface differ")
	}
}

// Types that reflect makes are the ones that the patch has. If reflect made
// one before the patch, there would be two.
func TestApplyReflectTypes(t *testing.T) {
	patch(t, "Method", "return reflect.ValueOf(v).Method(0).Interface()", `f := reflect.ValueOf(v).Method(0).Interface()
	_, ok := f.(func(Later, struct{ x int8 }) *Later)
	return ok
}

type Later struct{ n int8 }

func (Later) M(l Later, s struct{ x int8 }) *Later { return &l }

var later any = Later{}

func Known2() any {
	return []any{func(string, Later) {}, func(int, Later) {}, func(Later, int) {}, func() Later { return Later{} }, map[Later]int{}, later}`,
		"any { f := ", "any {\n\tif v == nil {\n\t\t_ = Known2()\n\t\tv = later\n\t}\n\tf := ")
	if got := testprog.Method(nil); got != true {
		t.Errorf("the type of a method value that reflect made is another one: %v", got)
	}

	testprog.Chans(testprog.Square{})
	const old = "return reflect.MakeChan("
	for typ, want := range map[string]string{"chan Square": "has already made the type chan testprog.Square with reflect", "chan Box": ""} {
		resp := Apply(request(t, "Chans", old, "if _, ok := v.("+typ+"); ok {\n\t\treturn 1\n\t}\n\treturn reflect.MakeChan("))
		if resp.OK != (want == "") || resp.NeedsRestart == resp.OK || !strings.Contains(resp.Error, want) {
			t.Errorf("%s: %q, want %q", typ, resp.Error, want)
		}
	}
	apply(t, request(t, "Chans"))
}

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
