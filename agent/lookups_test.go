package agent

import (
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"text/template"

	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/testprog"
)

// fill executes a template, or returns its error from "at" on.
func fill(text string, data any) string {
	var b strings.Builder
	if err := template.Must(template.New("t").Parse(text)).Execute(&b, data); err != nil {
		_, msg, _ := strings.Cut(err.Error(), "at ")
		return msg
	}
	return b.String()
}

const ticketRow = `func (t *Ticket) Row() string { return fmt.Sprint("row ", t.Seat/10) }` + "\n"

// lookupRequest is request, with methods that are looked up.
func lookupRequest(t *testing.T, funcs string, methods map[string]proto.Lookups, edits ...string) proto.Request {
	t.Helper()
	req := request(t, funcs, edits...)
	req.Methods = map[string]proto.Lookups{}
	for typ, m := range methods {
		prefix := strings.Repeat("*", strings.Count(typ, "*"))
		req.Methods[prefix+progPkg+"."+strings.TrimPrefix(typ, prefix)] = m
	}
	return req
}

func TestLookups(t *testing.T) {
	ticket, value := testprog.NewTicket(), *testprog.NewTicket()
	pass := testprog.Pass[int]{For: 7}
	early := reflect.ValueOf(ticket).MethodByName("Row").Interface().(func() string)
	type M = map[string]proto.Lookups
	both := func(names ...string) proto.Lookups { return proto.Lookups{New: names} }

	apply(t, lookupRequest(t, "(*Ticket).Row", M{
		"*Ticket":      both("Aisle", "Join", "Own", "Where", "VIP", "Label", "Nobody"),
		"Ticket":       both("Aisle", "Join", "Own", "Label"),
		"*Guest":       both("Label"),
		"Guest":        both("Label"),
		"Fare":         both("Most"),
		"Pass[int]":    both("Twice"),
		"*Pass[int]":   both("Twice"),
		"Pass[string]": both("Twice"),
	}, ticketRow, `
func (t *Ticket) Row() string { return fmt.Sprint("Row ", t.Seat/10) }
func (t Ticket) Aisle() bool { return t.Seat%10 == 2 }
func (t Ticket) Join(sep string, more ...any) string { return fmt.Sprint(t.Seat, sep, len(more), more) }
func (t Ticket) Own(v any, n int8, f float32) (string, error) {
	if n < 0 { return "", fmt.Errorf("negative for %s", t.Who) }
	return fmt.Sprintf("%v %v %v %s", v, n, f, t.Who), nil
}
func (t *Ticket) Where() *Place { return &Place{t} }
func (t *Ticket) VIP() bool { return t == nil }
func (t *Ticket) Nobody() string { panic("nobody") }
func (g Guest) Label() string { return "<" + g.Who + ">" }
func (f Fare) Most() (n int) { for _, c := range f { n = max(n, c) }; return n }
func (p Pass[T]) Twice() []T { return []T{p.For, p.For} }
type Place struct{ of *Ticket }
func (p *Place) Side() string { return p.of.Row() + " left" }
var _, _, _ any = Pass[string]{}, &Pass[int]{}, Pass[int]{}
`))
	for _, tc := range []struct {
		text string
		data any
		want string
	}{
		{"{{.Row}}", ticket, "Row 4"}, // not new, but changed
		{"{{.Row}}", value, `<.Row>: can't evaluate field Row in type testprog.Ticket`},
		{"{{.Name}} {{.Guest.Name}}", ticket, "guest Ann guest Ann"},
		{"{{.Aisle}}", ticket, "true"},
		{"{{.Aisle}}", value, "true"},
		{`{{.Join "-"}}`, ticket, "42-0 []"},
		{`{{.Join "-" 1 "b"}}`, value, "42-2 [1 b]"},
		{`{{.Own .Seat 3 1.5}}`, ticket, "42 3 1.5 Ann"},
		{`{{.Own nil 3 1.5}}`, value, "<nil> 3 1.5 Ann"},
		{`{{.Own 1 -3 1.5}}`, value, "<.Own>: error calling Own: negative for Ann"},
		{`{{.Own 1}}`, value, "<.Own>: wrong number of args for Own: want 3 got 1"},
		{"{{.Where.Side}}", ticket, "Row 4 left"}, // a type that came with it
		{"{{.VIP}}", ticket, "false"},
		{"{{.VIP}}", (*testprog.Ticket)(nil), "true"},
		{"{{.Nobody}}", ticket, "<.Nobody>: error calling Nobody: nobody"},
		{"{{.Label}} {{.Guest.Label}}", ticket, "<Ann> <Ann>"},
		{"{{.Label}} {{.Guest.Label}}", value, "<Ann> <Ann>"},
		{"{{range .}}{{.Label}}{{end}}", []testprog.Ticket{value}, "<Ann>"}, // it can take the address
		{"{{.Most}} {{.Sum}}", testprog.Fare{"a": 2, "b": 3}, "3 5"},
		{"{{.Twice}} {{.}}", pass, "[7 7] pass for 7"},
		{"{{.Twice}} {{.}}", &pass, "[7 7] pass for 7"},
		{"{{.Twice}}", testprog.Pass[string]{For: "x"}, "[x x]"},
		{"{{.Nothing}}", ticket, "<.Nothing>: can't evaluate field Nothing in type *testprog.Ticket"},
	} {
		for range 2 {
			if got := fill(tc.text, tc.data); got != tc.want {
				t.Errorf("%s on %T: %q, want %q", tc.text, tc.data, got, tc.want)
			}
			runtime.GC()
		}
	}
	if got := early(); got != "Row 4" {
		t.Errorf("a method taken before the patch: %q", got)
	}
	v := reflect.ValueOf(ticket)
	join := v.MethodByName("Join")
	if got, ok := join.Interface().(func(string, ...any) string); !ok || got("+", 1) != "42+1 [1]" {
		t.Errorf("as a func value: %T", join.Interface())
	}
	if f := v.MethodByName("Row"); f.MethodByName("Row").IsValid() || v.MethodByName("row").IsValid() {
		t.Error("found a method of a method, or one that is not exported")
	}
	if got := reflect.ValueOf(&struct{ fmt.Stringer }{pass}).Elem().Field(0).MethodByName("String").Call(nil)[0]; got.String() != "pass for 7" {
		t.Errorf("of an interface: %q", got)
	}
	for _, name := range []string{"Most", "Sum"} {
		hidden := ticket.Unexported().MethodByName(name)
		if !hidden.IsValid() || hidden.CanInterface() || hidden.Type() != reflect.TypeFor[func() int]() {
			t.Errorf("%s of an unexported field: %v", name, hidden)
		}
	}
	func() {
		defer func() {
			if e, ok := recover().(*reflect.ValueError); !ok || e.Method != "reflect.Value.MethodByName" {
				t.Errorf("for no value: %v", e)
			}
		}()
		reflect.Value{}.MethodByName("Row")
	}()

	// The next save changes one, one gets another signature, one is gone, and
	// so is one that the program was linked with. All others stay.
	req := lookupRequest(t, "Ticket.Aisle Ticket.Join (*Ticket).Join", M{
		"*Ticket": {New: []string{"Aisle", "Join", "Label"}, Gone: []string{"Row"}},
		"*Guest":  {},
		"Ticket":  {New: []string{"Aisle", "Join", "Label"}},
	}, ticketRow, `
func (t Ticket) Aisle() bool { return t.Seat%10 == 3 }
func (t Ticket) Join(n int) int { return t.Seat + n }
func (g Guest) Label() string { return "<" + g.Who + ">" }
`)
	req.Closures = map[string]string{progPkg + ".Ticket.Join": "", progPkg + ".(*Ticket).Join": ""}
	apply(t, req)
	for _, tc := range []struct {
		text string
		data any
		want string
	}{
		{"{{.Aisle}}", ticket, "false"},
		{"{{.Join 1}}", ticket, "43"},
		{"{{.Join 1}}", value, "43"},
		{"{{.Row}}", ticket, "<.Row>: can't evaluate field Row in type *testprog.Ticket"},
		{"{{.VIP}}", ticket, "<.VIP>: can't evaluate field VIP in type *testprog.Ticket"},
		{"{{.Label}}", ticket, "<Ann>"},
		{"{{.Label}}", &ticket.Guest, "<.Label>: can't evaluate field Label in type *testprog.Guest"},
		{"{{.Label}}", ticket.Guest, "<Ann>"},
	} {
		if got := fill(tc.text, tc.data); got != tc.want {
			t.Errorf("later, %s on %T: %q, want %q", tc.text, tc.data, got, tc.want)
		}
	}

	// A patch of a new method alone redirects what the earlier ones loaded.
	apply(t, lookupRequest(t, "Guest.Label (*Ticket).Label", nil, `func (g Guest) Name()`, `func (g Guest) Label() string { return "[" + g.Who + "]" }
func (g Guest) Name()`))
	if got := fill("{{.Label}}", ticket); got != "[Ann]" {
		t.Errorf("a new method that changed: %q", got)
	}
}

// Templates run while patches come.
func TestLookupsRace(t *testing.T) {
	ticket := testprog.NewTicket()
	tmpl := template.Must(template.New("t").Parse("{{.Count}} {{.Name}}"))
	apply(t, lookupRequest(t, "", map[string]proto.Lookups{"*Ticket": {New: []string{"Count"}}}, ticketRow, "func (t *Ticket) Count() int { return 0 }\n"))
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for last := "0 guest Ann"; !stop.Load(); {
				var b strings.Builder
				if err := tmpl.Execute(&b, ticket); err != nil || b.String() < last {
					t.Errorf("after %q: %q, %v", last, b.String(), err)
					return
				}
				last = b.String()
			}
		})
	}
	for n := range 10 {
		apply(t, lookupRequest(t, "(*Ticket).Count", map[string]proto.Lookups{"*Ticket": {New: []string{"Count"}}}, ticketRow, fmt.Sprintf("func (t *Ticket) Count() int { return %d }\n", n)))
		runtime.GC()
	}
	stop.Store(true)
	wg.Wait()
}

// What can't be found is an error before anything changes.
func TestLookupsRefused(t *testing.T) {
	for name, m := range map[string]map[string]proto.Lookups{
		"not in the patch": {"*Ticket": {New: []string{"Nope"}}},
		"an unknown type":  {"*Nope": {Gone: []string{"Row"}}},
	} {
		resp := Apply(lookupRequest(t, "", m))
		if resp.OK {
			t.Errorf("%s: patched", name)
		}
	}
	if got := fill("{{.Row}}", testprog.NewTicket()); !slices.Contains([]string{"row 4", "Row 4", "<.Row>: can't evaluate field Row in type *testprog.Ticket"}, got) {
		t.Errorf("got %q", got)
	}
}
