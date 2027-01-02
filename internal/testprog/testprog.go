// Package testprog is a program for the agent's tests to patch: they compile
// an edited copy of this file and load it into the test binary.
package testprog

import (
	"errors"
	"fmt"
	"reflect"
	"runtime"
)

var calls int

// Count counts its calls.
func Count() int { calls++; return calls }

func Greet(name string) string { return "hello " + name }

type Box struct{ n int }

func NewBox(n int) *Box { return &Box{n} }

func (b *Box) Get() int { return b.n }

type Shape interface{ Area() float64 }

type Square struct{ Side float64 }

func (s Square) Area() float64 { return s.Side * s.Side }

func Area(s Shape) float64 { return s.Area() }

// Kind uses a type switch, an assertion to an interface and errors.As.
func Kind(v any) string {
	switch v := v.(type) {
	case int, int64:
		return "integer"
	case string:
		return "string " + v
	case Shape:
		return fmt.Sprint("shape ", v.Area())
	}
	return "other"
}

type Failure struct{ Code int }

func (f *Failure) Error() string { return fmt.Sprint("failure ", f.Code) }

func Code(err error) int {
	var f *Failure
	if errors.As(err, &f) {
		return f.Code
	}
	return -1
}

// Day has enough cases for a jump table.
func Day(n int) string {
	switch n {
	case 0:
		return "sun"
	case 1:
		return "mon"
	case 2:
		return "tue"
	case 3:
		return "wed"
	case 4:
		return "thu"
	case 5:
		return "fri"
	case 6:
		return "sat"
	case 7:
		return "sun again"
	case 8:
		return "mon again"
	}
	return "?"
}

func Sum[T int | float64](xs []T) (s T) {
	for _, x := range xs {
		s += x
	}
	return s
}

func SumInts(xs ...int) int { return Sum(xs) }

func risky(n int) int {
	if n > 0 {
		panic(fmt.Sprint("risky ", n))
	}
	return n
}

func Safe(n int) (s string) {
	defer func() {
		if r := recover(); r != nil {
			s = fmt.Sprint("recovered ", r)
		}
	}()
	return fmt.Sprint(risky(n))
}

func Order() (s string) {
	for i := range 3 {
		defer func() { s += fmt.Sprint(i) }()
	}
	return "v1 "
}

// SafeLoop recovers with a defer in a loop, and SafeReturns with too many
// returns: the compiler doesn't open-code either defer. Without parameters
// they have less funcdata than Safe.
func SafeLoop() (s string) {
	for range 2 {
		defer func() {
			if r := recover(); r != nil {
				s = fmt.Sprint("loop ", r)
			}
		}()
	}
	return fmt.Sprint(risky(3))
}

func SafeReturns() (s string) {
	defer func() {
		if r := recover(); r != nil {
			s = fmt.Sprint("returns ", r)
		}
	}()
	defer leaf()
	if risky(0) == 1 {
		return "a"
	}
	if risky(0) == 2 {
		return "b"
	}
	if risky(0) == 3 {
		return "c"
	}
	if risky(0) == 4 {
		return "d"
	}
	if risky(0) == 5 {
		return "e"
	}
	if risky(0) == 6 {
		return "f"
	}
	if risky(0) == 7 {
		return "g"
	}
	return fmt.Sprint(risky(4))
}

func Where() (string, int) {
	pc, _, line, _ := runtime.Caller(0)
	return runtime.FuncForPC(pc).Name(), line
}

// Deep needs more stack than a goroutine starts with.
func Deep(n int, p *Box) int {
	var buf [64]int
	buf[n%64] = n
	if n == 0 {
		runtime.GC()
		return p.n + 1
	}
	return Deep(n-1, p) + buf[n%64] - n
}

// Fixed is patched to use an array type that the program does not have.
func Fixed(n int16) string { return "none" }

var fixed any

// Squares is large enough for the compiler to fill it in a function of its
// own. Nothing uses it, so the linker leaves both out.
var Squares = map[int]int{
	1: 1, 2: 4, 3: 9, 4: 16, 5: 25, 6: 36, 7: 49, 8: 64, 9: 81, 10: 100,
	11: 121, 12: 144, 13: 169, 14: 196, 15: 225, 16: 256, 17: 289, 18: 324, 19: 361, 20: 400,
	21: 441, 22: 484, 23: 529, 24: 576, 25: 625, 26: 676, 27: 729, 28: 784, 29: 841, 30: 900,
}

// Server is used by nothing, so the linker leaves it out. The Config is in the
// program: init stores the port in it.
var Server = &Config{Name: "server", Port: port()}

type Config struct {
	Name string
	Port int
}

func port() int { return 8080 }

func Encode(s string) string { return "plain " + s }

func Make(name string) func() string {
	return func() string { return name + " one" }
}

func Lost(name string) func() string {
	return func() string { return name + " one" }
}

func Busy(b *Box) int { return leaf() + 1 }

func leaf() int { return step() }

func step() int { return 1 }

// price gets other parameters. Total and Stay call it, and Stay can be made to
// be in the middle of two calls. Tell starts a goroutine for one.
func price(n int) int { return n * 10 }

func Total(n int) int { return price(n) }

func Stay(n int, in, on chan bool) int {
	a := price(n)
	in <- true
	<-on
	return a + price(n)
}

func Tell(n int, res chan int) { go tell(n, res) }

func tell(n int, res chan int) { res <- price(n) }

// Nothing here converts a Money to an interface or calls a method through
// one, so the linker leaves the methods out.
type Money struct{ Cents int }

func (m Money) String() string { return fmt.Sprintf("$%d.%02d", m.Cents/100, m.Cents%100) }

func (m *Money) add(cents int16) uint8 { m.Cents += int(cents); return 1 }

type Invoice struct {
	Total Money
	Lines []Money
}

func Show(in *Invoice) string { return fmt.Sprint(in.Total.Cents, len(in.Lines)) }

// First and Second each have a type row, the same to reflect.
func First(v any) (any, string) {
	type row struct{ n int }
	if r, ok := v.(row); ok {
		return v, fmt.Sprint("first ", r.n)
	}
	return row{1}, "none"
}

func Second(v any) (any, string) {
	type row struct{ n int }
	switch r := v.(type) {
	case int:
		return v, "int"
	case row:
		return v, fmt.Sprint("second ", r.n)
	}
	return row{2}, "none"
}

// Hooks and CallHook use func types that the descriptors of methods have too.
var Hooks = []any{func() { calls++ }, func(string) error { return nil }}

func CallHook(h any) string {
	switch h := h.(type) {
	case func():
		h()
		return "func()"
	case func(string) error:
		return fmt.Sprint(h(""))
	}
	return fmt.Sprintf("unknown %T", h)
}

// Values has some of types whose names are easy to get wrong, and types that
// only a value has.
type (
	meters      int
	list[T any] struct {
		v    T
		next *list[T]
	}
)

var Values = []any{
	make(chan (<-chan int)), make(chan<- chan int), struct {
		meters `unit:"m"`
		b      string
	}{}, meters(1), list[map[string]meters]{}, [8]string{}, func(...string) (int, error) { return 0, nil },
	new(interface{ hidden() }), map[struct{ a, b meters }]*list[meters]{},
}

func Known(vs []any) (n int) { return n }

// Same compares an itab made at run time with one that the patch has.
func Same(v any) bool { s, ok := v.(Shape); return ok && s != nil }

// Chans makes a type with reflect that nothing here has.
func Chans(v any) any {
	return reflect.MakeChan(reflect.ChanOf(reflect.BothDir, reflect.TypeOf(v)), 1).Interface()
}

// Method returns a value of a func type that only reflect knows here.
func Method(v any) any { return reflect.ValueOf(v).Method(0).Interface() }

// Weight is like Money: the program has the type, but not its method.
type Weight struct{ Grams int }

func (w Weight) String() string { return fmt.Sprint(w.Grams, "g") }

// Ticket and what follows are for templates, which look up methods by name.
type Ticket struct {
	Seat int
	Guest
	fare Fare
}

type Guest struct{ Who string }

type Fare map[string]int

type Pass[T any] struct{ For T }

func (t *Ticket) Row() string { return fmt.Sprint("row ", t.Seat/10) }

func (g Guest) Name() string { return "guest " + g.Who }

func (f Fare) Sum() (n int) {
	for _, c := range f {
		n += c
	}
	return n
}

func (p Pass[T]) String() string { return fmt.Sprint("pass for ", p.For) }

func NewTicket() *Ticket { return &Ticket{42, Guest{"Ann"}, Fare{"adult": 9}} }

// Unexported returns a value that reflect does not let anyone use.
func (t *Ticket) Unexported() reflect.Value { return reflect.ValueOf(t).Elem().Field(2) }

type Parcel struct{ Weight Weight }

func NewParcel() *Parcel { return &Parcel{Weight{1}} }

// Rule has a pointer of every kind that the compiler can lay out.
type Rule struct {
	Name  string
	Max   int
	Tags  []string
	Next  *Rule
	Check func(int) bool
	Any   any
	Shape Shape
}

// These get other initial values.
var (
	limit  = 10
	ratio  = 0.5
	unset  int
	title  = "hello"
	names  = []string{"a", "b", "c"}
	grid   = [3]int{1, 2, 3}
	first  = &grid[0]
	raw    = []byte("bytes")
	config = Rule{Name: "config", Max: 3}
	rules  = []Rule{
		{Name: "x", Max: 1, Tags: []string{"t"}, Next: &Rule{Name: "in"}, Check: Small, Any: 5, Shape: Square{2}},
		{Name: "y", Check: func(n int) bool { return n > 7 }, Any: "str"},
	}
)

func Small(n int) bool { return n < 5 }

func (r Rule) String() string {
	s := fmt.Sprintf("%v:%v:%v:%v:", r.Name, r.Max, r.Tags, r.Any)
	if r.Next != nil {
		s += "(" + r.Next.String() + ")"
	}
	if r.Check != nil {
		s += fmt.Sprintf("%v%v%v", r.Check(1), r.Check(6), r.Check(8))
	}
	if r.Shape != nil {
		s += fmt.Sprint(r.Shape.Area())
	}
	return s
}

// Vars describes the variables above.
func Vars() string {
	return fmt.Sprint(limit, " ", ratio, " ", unset, " ", title, " ", names, " ", grid, " ", *first, " ", string(raw), " ", config, " ", rules)
}

// Change changes one of the variables and returns a function that changes it
// back.
func Change(what string) (back func()) {
	r := rules[0]
	switch what {
	case "limit":
		limit++
		return func() { limit-- }
	case "element":
		names[1] = "B"
		return func() { names[1] = "b" }
	case "append":
		n := names
		names = append(names, "d")
		return func() { names = n }
	case "shorter":
		n := names
		names = names[:2]
		return func() { names = n }
	case "copy":
		n := names
		names = append([]string(nil), names...)
		return func() { names = n }
	case "nested element":
		rules[0].Tags[0] = "T"
		return func() { rules[0].Tags[0] = "t" }
	case "nested pointer":
		next := *r.Next
		rules[0].Next = &next
	case "pointee":
		r.Next.Max = 1
		return func() { r.Next.Max = 0 }
	case "function":
		rules[0].Check = func(int) bool { return r.Max == 1 }
	case "interface":
		rules[0].Any = 6
	case "nil":
		all := rules
		rules = nil
		return func() { rules = all }
	}
	return func() { rules[0] = r }
}

// Torn reads two variables again and again, as fast as it can, and reports
// whether it ever got half of one. Every string is as long as its first byte
// says, and has nothing else in it, and so is every slice.
func Torn(n int) string {
	for range n {
		if s := word; len(s) != int(s[0]-'a') || s[len(s)-1] != s[0] {
			return fmt.Sprintf("string of %d: %q", len(s), s[:1])
		}
		if s := lens; len(s) != s[0] || cap(s) != s[0] || s[len(s)-1] != s[0] {
			return fmt.Sprintf("slice of %d, cap %d: %d", len(s), cap(s), s[0])
		}
	}
	return ""
}

var (
	word = "b"
	lens = []int{1}
)

// Spin takes about as long as Torn does, without the variables.
func Spin(n int) (sum int) {
	for i := range n * 4 {
		sum += i ^ n
	}
	return sum
}

// Heap puts pointers to the heap in what the variables point to. ok reports
// whether that is still what they hold, and takes them out again.
func Heap() (ok func() bool) {
	made := func(b byte) string {
		s := make([]byte, 100)
		for i := range s {
			s[i] = b
		}
		return string(s)
	}
	name, r := names[1], rules[0]
	names[1], rules[0].Next = made('n'), &Rule{Name: made('r'), Tags: []string{made('t')}}
	return func() bool {
		next := rules[0].Next
		good := names[1] == made('n') && next.Name == made('r') && next.Tags[0] == made('t')
		names[1], rules[0] = name, r
		return good
	}
}

// conf is an object that other code takes a pointer to.
var conf = &Rule{Name: "conf", Max: 1, Tags: []string{"c"}, Next: &Rule{Name: "deep"}, Shape: &Box2{3}}

type Box2 struct{ side float64 }

func (b *Box2) Area() float64 { return b.side }

func ConfTags() []string { return conf.Tags }

// TakeConf returns a function that describes conf's object, the one after it
// and its shape, by pointers from now, and then conf. change changes them all.
func TakeConf() (show func() string, change func(by int)) {
	c, n, b := conf, conf.Next, conf.Shape.(*Box2)
	return func() string {
			return fmt.Sprint(c.Name, c.Max, c.Tags, n.Name, n.Max, b.side) + " " + fmt.Sprint(conf.Name, conf.Max, conf.Tags, conf.Next.Name, conf.Next.Max, conf.Shape.Area())
		}, func(by int) {
			c.Max, n.Max, b.side = c.Max+by, n.Max+by, b.side+float64(by)
		}
}

// The initial values of these are computed, and nothing else uses them.
var (
	Greeting = fmt.Sprint("computed ", Small(1))
	Places   = map[string][]*Box{"a": {NewBox(1)}}
	ErrFull  = fmt.Errorf("full")
)
