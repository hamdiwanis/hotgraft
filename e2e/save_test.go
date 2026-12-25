//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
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

// TestSaveWhileCompiling saves files while hgo compiles an earlier save. The
// compiler reads some of them after that and others not. What it makes of the
// mix must not reach the program, nor hgo's output.
func TestSaveWhileCompiling(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script for the go command")
	}
	// Compilers wait while the file hold is there, and those that did wait
	// again at their end while there is the file end.
	dir := t.TempDir()
	hold, end := filepath.Join(dir, "hold"), filepath.Join(dir, "end")
	goCmd := filepath.Join(dir, "go")
	if err := os.WriteFile(goCmd, []byte(`#!/bin/sh
dir=`+dir+`
if [ "$1 $2" != "tool compile" ] || ! [ -e $dir/hold ]; then
	exec `+goBin()+` "$@"
fi
: > $dir/begun.$$
while [ -e $dir/hold ]; do sleep 0.02; done
`+goBin()+` "$@"
status=$?
mv $dir/begun.$$ $dir/ended.$$
while [ -e $dir/end ]; do sleep 0.02; done
rm $dir/ended.$$
exit $status
`), 0o755); err != nil {
		t.Fatal(err)
	}
	set := func(file string) {
		t.Helper()
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(file string) {
		t.Helper()
		if err := os.Remove(file); err != nil {
			t.Fatal(err)
		}
	}
	count := func(what string) int {
		files, _ := filepath.Glob(filepath.Join(dir, what+".*"))
		return len(files)
	}
	pkg := func(name, imports, body, more string) map[string]string {
		return map[string]string{name + "/" + name + ".go": "package " + name + "\n" + imports + "\nfunc Get() string { return " + body + " }\n" + more}
	}
	files := map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.25\n",
		"main.go": serve("\t\"example.com/app/a\"\n\t\"example.com/app/b\"\n\t\"example.com/app/c\"\n\t\"example.com/app/d\"", "a.Get(), b.Get(), c.Get(), len(d.Get()) > 0", ""),
	}
	for _, n := range []string{"a", "b", "c", "d"} {
		for name, src := range pkg(n, "", `"`+n+`1"`, "\nconst K = 1\n") {
			files[name] = src
		}
	}
	mod := t.TempDir()
	writeFiles(t, mod, files)
	addr := freeAddr(t)
	s := StartFlags(t, mod, ".", addr, []string{"-go", goCmd}, addr)

	both := func(ms ...map[string]string) map[string]string {
		out := map[string]string{}
		for _, m := range ms {
			for name, src := range m {
				out[name] = src
			}
		}
		return out
	}
	useB := "\nimport \"example.com/app/b\"\n"
	for _, tc := range []struct {
		name    string
		first   map[string]string
		between map[string]string // what the compilers would read
		then    map[string]string
		want    Verdict
		page    string
	}{
		{"two that need each other", pkg("a", "", `"a2"`, ""), nil,
			both(pkg("a", useB, `"a3" + b.New()`, ""), pkg("b", "", `"b3"`, "\nfunc New() string { return \"new\" }\n")), Patched, "a3new b3 c1 true"},
		{"a mistake is put right", pkg("a", useB, `"a4" + b.Newer()`, ""), nil, pkg("a", useB, `"a4" + b.New()`, ""), Patched, "a4new b3 c1 true"},
		{"a constant again", pkg("b", "\nimport \"fmt\"\n", `fmt.Sprint("b", K)`, "\nconst K = 5\n\nfunc New() string { return \"new\" }\n"), nil,
			both(pkg("b", "\nimport \"fmt\"\n", `fmt.Sprint("b", K)`, "\nconst K = 6\n\nfunc New() string { return \"new\" }\n"),
				pkg("a", useB+"\nimport \"fmt\"\n", `fmt.Sprint("a", b.K, b.New())`, "")), Patched, "a6new b6 c1 true"},
		{"taken back", pkg("c", "", `"c2"`, "\nconst K = 1\n"), nil, pkg("c", "", `"c1"`, "\nconst K = 1\n"), NoChange, "a6new b6 c1 true"},
		{"no need to restart after all", pkg("c", "", `"c3"`, "\nconst K = 1\n\nvar v = 1\n\nfunc init() { v = 2 }\n"), nil, pkg("c", "", `"c3"`, "\nconst K = 1\n"), Patched, "a6new b6 c3 true"},
		{"there and back", pkg("c", "", `"c4"`, "\nconst K = 1\n"), pkg("c", "", `"wrong"`, "\nconst K = 1\n"), pkg("c", "", `"c4"`, "\nconst K = 1\n"), Patched, "a6new b6 c4 true"},
		{"one back, one on", both(pkg("c", "", `"c5"`, "\nconst K = 1\n"), pkg("d", "", `"d5"`, "")), both(pkg("c", "", `"wrong"`, "\nconst K = 1\n"), pkg("d", "", `""`, "")),
			both(pkg("c", "", `"c5"`, "\nconst K = 1\n"), pkg("d", "", `"d6"`, "")), Patched, "a6new b6 c5 true"},
	} {
		wait := func(ok func() bool) {
			for t0 := time.Now(); !ok(); time.Sleep(5 * time.Millisecond) {
				if time.Since(t0) > time.Minute {
					t.Fatalf("%s: hgo compiles nothing:\n%s", tc.name, s.Log())
				}
			}
		}
		set(hold)
		save(t, s, tc.first)
		wait(func() bool { return count("begun") > 0 })
		if tc.between != nil {
			save(t, s, tc.between)
			set(end)
			remove(hold)
			wait(func() bool { return count("ended") > 0 && count("begun") == 0 })
			save(t, s, tc.then)
			remove(end)
		} else {
			save(t, s, tc.then)
			remove(hold)
		}
		// One answer to both.
		step(t, s, tc.name, nil, tc.want, tc.page)
	}

	// A program that writes files all the time must not keep others from
	// being patched, and what it does in one package does no harm.
	for _, names := range [][]string{{"d"}, {"b", "d"}} {
		stop, stopped := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(stopped)
			for i := 0; ; i++ {
				for _, n := range names {
					more := "\nfunc New() string { return \"new\" }\n\nconst K = 6\n"
					for name, src := range pkg(n, "", fmt.Sprintf(`"%s %d"`, n, i), more) {
						writeAtomic(t, filepath.Join(mod, name), src)
					}
				}
				select {
				case <-stop:
					return
				case <-time.After(30 * time.Millisecond):
				}
			}
		}()
		time.Sleep(100 * time.Millisecond)
		want, t0 := fmt.Sprintf("c%d", 10+len(names)), time.Now()
		save(t, s, pkg("c", "", `"`+want+`"`, "\nconst K = 1\n"))
		for !strings.Contains(s.Body("/"), want) {
			if time.Since(t0) > time.Minute {
				t.Errorf("%v change all the time: no patch in a minute:\n%s", names, s.Log())
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Logf("%v change all the time: patched after %v", names, time.Since(t0).Round(time.Millisecond))
		close(stop)
		<-stopped
	}
	if m := regexp.MustCompile("(?m)^hgo [✗↻].*").FindAllString(s.Log(), -1); len(m) > 0 {
		t.Errorf("hgo reports what was put right, or restarts for it: %q\n%s", m, s.Log())
	}
}
