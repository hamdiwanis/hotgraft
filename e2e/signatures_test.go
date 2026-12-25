//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSignatures changes the signatures of functions together with all their
// callers.
func TestSignatures(t *testing.T) {
	prog := func(value, decls string) map[string]string {
		return map[string]string{"main.go": serve("", value, decls)}
	}
	const (
		f1     = "func price(n int) int { return n * 10 }\n"
		f2     = "func price(n int, tax string) (int, error) { return n*10 + len(tax), nil }\n"
		f3     = "func price(n int, tax string) (int, error) { return n*100 + len(tax), nil }\n"
		total  = "func total(n int) string { return fmt.Sprint(price(n%s)) }\n"
		method = "type shop struct{ n int }\n\nvar s any = &shop{4}\n\nfunc (s *shop) sell(%s) int { return s.n * %s }\n"
	)
	s := startOne(t, prog("total(2)", f1+fmt.Sprintf(total, "")))
	step(t, s, "parameter and result", prog("total(2)", f2+fmt.Sprintf(total, `, "abc"`)), Patched, "23 <nil>")
	step(t, s, "body alone", prog("total(2)", f3+fmt.Sprintf(total, `, "abc"`)), Patched, "203 <nil>")
	step(t, s, "and back", prog("total(2)", f1+fmt.Sprintf(total, "")), Patched, "20")
	step(t, s, "caller that no patch had", prog("total(2), price(5)", f1+fmt.Sprintf(total, "")), Patched, "20 50")
	step(t, s, "called by the handler itself", prog("price(2)", f1), Patched, "20")
	step(t, s, "parameter, for that", prog(`fmt.Sprint(price(2, "xy"))`, f2), Patched, "22 <nil>")
	step(t, s, "removed", prog(`"none"`, ""), Patched, "none")
	step(t, s, "back with the first signature", prog("price(3)", f1), Patched, "30")

	step(t, s, "method, new", prog("price(3), s.(*shop).sell(1)", f1+fmt.Sprintf(method, "n int", "n")), Patched, "30 4")
	step(t, s, "method", prog(`price(3), s.(*shop).sell(2, "abc")`, f1+fmt.Sprintf(method, "n int, s2 string", "n * len(s2)")), Patched, "30 24")
	step(t, s, "method, and its caller is a goroutine", prog(`price(3), func() int { ch := make(chan int); go func() { ch <- s.(*shop).sell() }(); return <-ch }()`, f1+fmt.Sprintf(method, "", "7")), Patched, "30 28")
	step(t, s, "interface", prog(`price(3), s.(interface{ sell() int }).sell()`, f1+fmt.Sprintf(method, "", "7")), Restart, "30 28")
}

// TestSignatureRestarts has a case for each way in which something could still
// get to the old function.
func TestSignatureRestarts(t *testing.T) {
	const f1, f2 = "func f(n int) int { return n }\n", "func f(n int, s string) int { return n + len(s) }\n"
	for _, tc := range []struct {
		name          string
		imports       string
		before, after [2]string // the page's value and more declarations
		page          string
		why           string
	}{
		{"loop in a goroutine", "\t\"time\"",
			[2]string{"last > 0", f1 + "var last int\nfunc loop() { for { last = f(1); time.Sleep(time.Millisecond) } }\nfunc init() { go loop() }\n"},
			[2]string{"last > 1", f2 + "var last int\nfunc loop() { for { last = f(1, \"ab\"); time.Sleep(time.Millisecond) } }\nfunc init() { go loop() }\n"},
			"true", "signature changed: main.f, called by main.loop, which is still running"},
		// No goroutine is in the loop any more, or in the call that it deferred.
		{"deferred in a loop over a function", "",
			[2]string{"f(1)", f1 + "func seq(yield func() bool) { yield() }\nfunc wait() { for range seq { defer f(1) }; select {} }\nfunc init() { go wait() }\n"},
			[2]string{"f(1, \"ab\")", f2 + "func seq(yield func() bool) { yield() }\nfunc wait() { for range seq { defer f(1, \"ab\") }; select {} }\nfunc init() { go wait() }\n"},
			"3", "signature changed: main.f, called by main.wait, which is still running"},
		{"function value", "",
			[2]string{"run()", f1 + "var hooks = map[string]any{}\nfunc init() { hooks[\"f\"] = f }\nfunc run() int { return hooks[\"f\"].(func(int) int)(1) }\n"},
			[2]string{"run()", f2 + "var hooks = map[string]any{}\nfunc init() { hooks[\"f\"] = f }\nfunc run() int { return hooks[\"f\"].(func(int, string) int)(1, \"x\") }\n"},
			"2", "signature changed: main.f, which main.init.0 uses as a value"},
		{"handler", "",
			[2]string{"1", "func f(w http.ResponseWriter, r *http.Request) {}\nfunc init() { http.HandleFunc(\"/f\", f) }\n"},
			[2]string{"2", "func f(s string) http.HandlerFunc { return func(w http.ResponseWriter, r *http.Request) {} }\nfunc init() { http.HandleFunc(\"/f\", f(\"x\")) }\n"},
			"2", "signature changed: main.f, which main.init.0 uses as a value"},
		{"interface", "\t\"io\"",
			[2]string{"closes(new(res))", "type res struct{ n int }\nfunc (r *res) Close() {}\nfunc closes(x any) bool { _, ok := x.(io.Closer); return ok }\n"},
			[2]string{"closes(new(res))", "type res struct{ n int }\nfunc (r *res) Close() error { return nil }\nfunc closes(x any) bool { _, ok := x.(io.Closer); return ok }\n"},
			"true", "signature changed: main.(*res).Close, which is a method of io.Closer"},
		{"template", "\t\"strings\"\n\t\"text/template\"",
			[2]string{"show()", "type res struct{ n int }\nfunc (r *res) Name() string { return \"a\" }\n" + show("{{.Name}}")},
			[2]string{"show()", "type res struct{ n int }\nfunc (r *res) Name(s string) string { return s }\n" + show("{{.Name `b`}}")},
			"b", "signature changed: main.(*res).Name, and text/template looks up methods by name"},
		{"variable", "",
			[2]string{"v", f1 + "var v = f(1)\n"},
			[2]string{"v", f2 + "var v = f(1, \"abc\")\n"},
			"4", "signature changed: main.f, called by main.init, which only runs at startup"},
		{"generic", "",
			[2]string{"g(1)", "func g[T any](x T) T { return x }\n"},
			[2]string{"g(1, 2)", "func g[T any](x T, n int) T { return x }\n"},
			"1", "signature changed: main.g, which is generic"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := startOne(t, map[string]string{"main.go": serve(tc.imports, tc.before[0], tc.before[1])})
			if strings.Contains(tc.after[1], "loop()") {
				time.Sleep(10 * time.Millisecond)
			}
			step(t, s, "change", map[string]string{"main.go": serve(tc.imports, tc.after[0], tc.after[1])}, Restart, tc.page)
			if !strings.Contains(s.Log(), tc.why) {
				t.Errorf("hgo did not say %q:\n%s", tc.why, s.Log())
			}
		})
	}
}

func show(text string) string {
	return "func show() string {\n\tvar sb strings.Builder\n\t_ = template.Must(template.New(\"\").Parse(\"" + text + "\")).Execute(&sb, new(res))\n\treturn sb.String()\n}\n"
}

// TestSignatureBusy changes a signature back and forth while requests run the
// function. No answer may be missing, or mix the two versions.
func TestSignatureBusy(t *testing.T) {
	prog := func(tag string) map[string]string {
		params, args := "", ""
		if tag != "" {
			params, args = ", a, b string", `, "`+tag+`", "`+tag+`"`
			tag = "+a+b"
		}
		return map[string]string{"main.go": serve("\t\"strings\"", "calls.Add(1), page(30)", `var calls atomic.Int64

func word(n int`+params+`) string { return strings.Repeat("x", n)`+tag+` }

func page(n int) string {
	if n == 0 {
		return "."
	}
	return word(3`+args+`) + page(n-1)
}
`)}
	}
	files := prog("")
	files["main.go"] = strings.Replace(files["main.go"], "\t\"strings\"", "\t\"strings\"\n\t\"sync/atomic\"", 1)
	s := startOne(t, files)
	count := func() (n int) {
		if _, err := fmt.Sscan(s.Body("/"), &n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	stop := make(chan bool)
	var wg sync.WaitGroup
	var mu sync.Mutex
	bad, n, before := map[string]int{}, 0, count()
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				code, _, body := s.Get("/")
				words := strings.Fields(body)
				ok := code == 200 && len(words) == 2
				if ok {
					w := strings.Split(strings.TrimSuffix(words[1], "."), "xxx")
					for _, tag := range w[1:] {
						ok = ok && (tag == "" || tag == "AA" || tag == "BB")
					}
					ok = ok && len(w) == 31
				}
				mu.Lock()
				if n++; !ok {
					bad[body]++
				}
				mu.Unlock()
			}
		}()
	}
	for i := range 12 {
		files := prog([]string{"A", "", "B"}[i%3])
		files["main.go"] = strings.Replace(files["main.go"], "\t\"strings\"", "\t\"strings\"\n\t\"sync/atomic\"", 1)
		save(t, s, files)
		if v, detail := s.Verdict(); v != Patched {
			t.Fatalf("change %d: %s %s", i, v, detail)
		}
	}
	close(stop)
	wg.Wait()
	if len(bad) > 0 {
		t.Errorf("wrong answers: %v", bad)
	}
	if got := count() - before; got != n+1 {
		t.Errorf("the program counted %d requests, want %d", got, n+1)
	}
	t.Logf("%d requests", n)
}

// TestSignaturePackages changes signatures whose callers are in other packages,
// two of them at once, while clients send requests.
func TestSignaturePackages(t *testing.T) {
	version := func(f, call, g, sum string) map[string]string {
		return map[string]string{
			"main.go": serve("\t\"example.com/app/lib\"\n\t\"example.com/app/mid\"", "answer()",
				"func answer() string { return fmt.Sprint(mid.G("+g+"), lib.F("+call+")) }\n"),
			"mid/mid.go": "package mid\n\nimport \"example.com/app/lib\"\n\nfunc G(" + sum + ") int { return n * lib.F(" + call + ") }\n",
			"lib/lib.go": "package lib\n\n" + f + "\n",
		}
	}
	const f1, f2 = "func F(n int) int { return n }", "func F(s string, n int) int { return n + len(s) }"
	one, two := version(f1, "2", "10, 20", "n, _ int"), version(f2, `"abc", 2`, "10", "n int")
	s := startOne(t, one)
	if got := s.Body("/"); got != "20 2\n" {
		t.Fatalf("got %q", got)
	}
	stop, wg := make(chan bool), sync.WaitGroup{}
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				// A request that a patch falls into can have a part of both.
				switch got := s.Body("/"); got {
				case "20 2\n", "50 5\n", "20 5\n", "50 2\n":
				default:
					t.Errorf("a client got %q", got)
					return
				}
			}
		})
	}
	for range 3 {
		step(t, s, "new signatures", two, Patched, "50 5")
		step(t, s, "the old ones", one, Patched, "20 2")
	}
	close(stop)
	wg.Wait()

	// The compiler makes a method of O for the one of T. O comes with a patch
	// first, and then the program starts with it.
	field := ""
	method := func(params, body, args string) map[string]string {
		return map[string]string{
			"main.go": serve("\t\"example.com/app/lib\"\n\t\"example.com/app/mid\"", "mid.G(1), lib.F(1), o.M("+args+")",
				"type O struct{ lib.T"+field+" }\n\nvar o, kept = &O{T: lib.T{N: 1}}, any(new(O))\n"),
			"mid/mid.go": "package mid\n\nfunc G(n int) int { return n }\n",
			"lib/lib.go": "package lib\n\n" + f1 + "\n\ntype T struct{ N int }\n\nfunc (t *T) M(" + params + ") int { return " + body + " }\n",
		}
	}
	step(t, s, "a method", method("", "t.N * 100", ""), Patched, "1 1 100")
	step(t, s, "a method promoted in another package", method("n int, s string", "t.N*100 + n + len(s)", `7, "ab"`), Patched, "1 1 109")
	field = "; n int"
	step(t, s, "a field", method("", "t.N * 100", ""), Restart, "1 1 100")
	step(t, s, "a method of a type that was there at the start", method("n int, s string", "t.N*100 + n + len(s)", `7, "ab"`), Patched, "1 1 109")
	step(t, s, "the page needs an interface with it", map[string]string{"main.go": strings.Replace(method("", "", "")["main.go"],
		"o.M()", "kept.(interface{ M(int, string) int }) != nil", 1)}, Restart, "1 1 true")

	loop := func(files map[string]string, call string) map[string]string {
		files["mid/mid.go"] += "\nfunc init() { go loop() }\n\nfunc loop() { for { lib.F(" + call + "); time.Sleep(time.Millisecond) } }\n"
		files["mid/mid.go"] = strings.Replace(files["mid/mid.go"], "import ", "import \"time\"\nimport ", 1)
		return files
	}
	step(t, s, "a loop at startup", loop(one, "2"), Restart, "20 2")
	step(t, s, "that calls it", loop(two, `"abc", 2`), Restart, "50 5")
	if want := "signature changed: lib.F, called by mid.loop, which is still running"; !strings.Contains(s.Log(), want) {
		t.Errorf("hgo did not say %q:\n%s", want, s.Log())
	}
}
