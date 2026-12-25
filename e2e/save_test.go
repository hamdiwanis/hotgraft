//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// answer is what a request got, and when.
type answer struct {
	start, end time.Time
	body       string
	status     int
}

// load sends requests from n clients until the function it returns is called,
// which returns the answers.
func load(s *Session, n int) func() []answer {
	var mu sync.Mutex
	var all []answer
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for range n {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(time.Millisecond):
				}
				a := answer{start: time.Now()}
				a.status, _, a.body = s.Get("/")
				a.end = time.Now()
				mu.Lock()
				all = append(all, a)
				mu.Unlock()
			}
		})
	}
	return func() []answer { close(stop); wg.Wait(); return all }
}

// TestManyPackages changes a constant that 20 packages have compiled in, while
// the program is busy. They have to change in one moment: when anything has run
// new code, nothing runs old code any more.
func TestManyPackages(t *testing.T) {
	const n = 20
	key := func(v string) map[string]string {
		return map[string]string{"key/key.go": "package key\n\nconst K = \"" + v + "\"\n\nfunc Get() string { return K }\n"}
	}
	files := key("v1")
	imports, calls := []string{`"time"`, `"sync/atomic"`, `"example.com/app/key"`}, []string{"key.Get"}
	for i := range n {
		p := fmt.Sprintf("p%02d", i)
		files[p+"/p.go"] = "package " + p + "\n\nimport \"example.com/app/key\"\n\nfunc Get() string { return key.K }\n"
		imports, calls = append(imports, `"example.com/app/`+p+`"`), append(calls, p+".Get")
	}
	files["main.go"] = serve("\t"+strings.Join(imports, "\n\t"), "page()", `
var all = []func() string{`+strings.Join(calls, ", ")+`}

func page() string {
	s := fmt.Sprint(bad.Load(), " times old code after new:")
	for _, f := range all {
		s += " " + f()
	}
	return s
}

var bad atomic.Int64

func init() {
	for range 2 {
		go func() {
			last := ""
			for {
				for _, f := range all {
					v := f()
					if v < last {
						bad.Add(1)
					}
					last = v
				}
				time.Sleep(20 * time.Microsecond)
			}
		}()
	}
}
`)
	page := func(v string) string { return "0 times old code after new:" + strings.Repeat(" "+v, n+1) }
	s := startOne(t, files)
	stop := load(s, 4)
	at := time.Now()
	for v := 2; v <= 6; v++ {
		step(t, s, "the constant", key(fmt.Sprint("v", v)), Patched, page(fmt.Sprint("v", v)))
	}
	answers := stop()
	mixed := 0
	for v := 1; v < 6; v++ {
		// Requests that were under way at the switch may have both. All others
		// ended before it or started after it.
		var old, first time.Time
		for _, a := range answers {
			if a.status != 200 {
				t.Fatalf("a request failed %v after the first save: %d %s", a.start.Sub(at), a.status, a.body)
			}
			has, new := false, false
			for f := range strings.FieldsSeq(a.body[strings.Index(a.body, ":")+1:]) {
				has, new = has || f <= fmt.Sprint("v", v), new || f > fmt.Sprint("v", v)
			}
			if has && a.start.After(old) {
				old = a.start
			}
			if new && (first.IsZero() || a.end.Before(first)) {
				first = a.end
			}
			if has && new {
				mixed++
			}
		}
		if old.After(first) {
			t.Errorf("v%d: a request started %v after an answer from new code, and got old code", v, old.Sub(first))
		}
	}
	t.Logf("%d requests, %d under way when the code changed", len(answers), mixed)
}

// TestOneOfTwo: if one of the packages of a save does not compile, the others
// are not patched either, until it does.
func TestOneOfTwo(t *testing.T) {
	pkg := func(name, body string) map[string]string {
		return map[string]string{name + "/" + name + ".go": "package " + name + "\n\nimport \"example.com/app/base\"\n\nfunc Get() string { return " + body + " + base.Get() }\n"}
	}
	both := func(a, b, c string) map[string]string {
		files := pkg("a", a)
		for _, m := range []map[string]string{pkg("b", b), {"base/base.go": "package base\n\nfunc Get() string { return " + c + " }\n"}} {
			for name, src := range m {
				files[name] = src
			}
		}
		return files
	}
	files := both(`"a1"`, `"b1"`, `"c1"`)
	files["main.go"] = serve("\t\"example.com/app/a\"\n\t\"example.com/app/b\"", "a.Get(), b.Get()", "")
	s := startOne(t, files)
	for _, tc := range [][3]string{{`"a2"`, `missing`, `"c2"`}, {`missing`, `"b3"`, `"c3"`}, {`"a4"`, `"b4"`, "missing"}} {
		step(t, s, fmt.Sprint(tc), both(tc[0], tc[1], tc[2]), Refused, "a1c1 b1c1")
	}
	step(t, s, "all fine", both(`"a5"`, `"b5"`, `"c5"`), Patched, "a5c5 b5c5")
	step(t, s, "one fine", both(`"a6"`, `missing`, `"c6"`), Refused, "a5c5 b5c5")
	step(t, s, "then the other", pkg("b", `"b7"`), Patched, "a6c6 b7c6")
	// The code that each needs of the other packages is new.
	step(t, s, "new functions", map[string]string{
		"base/base.go": "package base\n\nfunc Get() string { return New() }\n\nfunc New() string { return \"c8\" }\n",
		"a/a.go":       "package a\n\nimport \"example.com/app/base\"\n\nfunc Get() string { return New() }\n\nfunc New() string { return \"a8\" + base.New() }\n",
		"b/b.go":       "package b\n\nimport \"example.com/app/base\"\n\nimport \"example.com/app/a\"\n\nfunc Get() string { return a.New() + base.New() }\n",
	}, Patched, "a8c8 a8c8c8")
}
