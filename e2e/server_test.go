//go:build e2e

package e2e

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestServer makes typical edits to examples/server, a small HTTP service
// written like ordinary code, and checks that each one is live and that the
// in-memory visit count survives every patch.
func TestServer(t *testing.T) {
	addr := freeAddr(t)
	s := Start(t, root, "./examples/server", addr, "-addr", addr)

	visitRE := regexp.MustCompile(`visit (\d+)`)
	visits := func(name string) int {
		m := visitRE.FindStringSubmatch(s.Body("/hello?name=" + name))
		if m == nil {
			return -1
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	stat := func(key string) any { return s.JSON("/stats")[key] }
	ticks := func() float64 { f, _ := stat("ticks").(float64); return f }
	list := func(key string) []any { l, _ := stat(key).([]any); return l }
	r := func(file, old, new string) Replace { return Replace{file, old, new} }

	edits := []Edit{
		{Name: "method body (string literal)",
			Saves: []Replace{r("main.go", `"%s, %s! (visit %d)\n"`, `"%s, %s!! (visit %d)\n"`)},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/hello?name=bob"), "!!") }},
		{Name: "constant used by a method",
			Saves: []Replace{r("main.go", `const greeting = "hello"`, `const greeting = "hi"`)},
			Want:  Patched, Check: func() bool { return strings.HasPrefix(s.Body("/hello?name=bob"), "hi,") }},
		{Name: "closure in middleware",
			Saves: []Replace{r("main.go", "\t\tstart := time.Now()\n", "\t\tstart := time.Now()\n\t\tw.Header().Set(\"X-Hot\", \"1\")\n")},
			Want:  Patched, Check: func() bool { _, h, _ := s.Get("/health"); return h.Get("X-Hot") == "1" }},
		{Name: "generic function",
			Saves: []Replace{r("util.go", "\tif len(keys) > n {", "\tn = 1\n\tif len(keys) > n {")},
			Want:  Patched, Check: func() bool { return len(list("top")) == 1 }},
		{Name: "method of a generic type",
			Saves: []Replace{r("util.go", "if len(r.items) > r.max {", "for len(r.items) > 2 {")},
			Want:  Patched, Check: func() bool {
				for i := range 4 {
					s.Body(fmt.Sprintf("/hello?name=x%d", i))
				}
				return len(list("recent")) <= 2
			}},
		{Name: "function in a second file",
			Saves: []Replace{r("util.go", `w.Write([]byte("ok\n"))`, `w.Write([]byte("ok!\n"))`)},
			Want:  Patched, Check: func() bool { return s.Body("/health") == "ok!\n" }},
		{Name: "new helper function, not called yet",
			Saves: []Replace{
				r("util.go", "import (\n\t\"net/http\"", "import (\n\t\"net/http\"\n\t\"strings\""),
				r("util.go", "func sum(", "func shout(s string) string { return strings.ToUpper(s) }\n\nfunc sum(")},
			Want: NoChange},
		{Name: "call a new helper", OwnState: true, // visits are counted under "alice!" now
			Saves: []Replace{
				r("main.go", "\t\tname = \"world\"\n\t}\n", "\t\tname = \"world\"\n\t}\n\tname = loud(name)\n"),
				r("main.go", "func logging(", "func loud(s string) string { return s + \"!\" }\n\nfunc logging(")},
			Want: Patched, Check: func() bool { return strings.Contains(s.Body("/hello?name=bob"), "bob!!") }},
		{Name: "std function the program never called",
			Saves: []Replace{
				r("main.go", "\"net/http\"\n\t\"sync\"", "\"net/http\"\n\t\"strings\"\n\t\"sync\""),
				r("main.go", "\t\tname = \"world\"\n\t}\n", "\t\tname = \"world\"\n\t}\n\tname = strings.Title(name)\n")},
			Want: Patched, Check: func() bool { return strings.Contains(s.Body("/hello?name=bob"), "Bob!") }},
		{Name: "std package the program never imported",
			Saves: []Replace{
				r("util.go", "import (\n\t\"net/http\"", "import (\n\t\"crypto/sha1\"\n\t\"fmt\"\n\t\"net/http\""),
				r("util.go", `w.Write([]byte("ok\n"))`, `fmt.Fprintf(w, "ok %x\n", sha1.Sum([]byte("ok")))`)},
			Want: Patched, Check: func() bool { return strings.HasPrefix(s.Body("/health"), "ok 7a85") }},
		{Name: "std package with init code the program never linked",
			Saves: []Replace{
				r("util.go", "import (\n\t\"net/http\"", "import (\n\t\"encoding/csv\"\n\t\"net/http\""),
				r("util.go", `w.Write([]byte("ok\n"))`, "cw := csv.NewWriter(w)\n\tcw.Write([]string{\"ok\", \"csv\"})\n\tcw.Flush()")},
			Want: Patched, Check: func() bool { return s.Body("/health") == "ok,csv\n" }},
		{Name: "std package whose init registers things (expvar)",
			Saves: []Replace{
				r("util.go", "import (\n\t\"net/http\"", "import (\n\t\"expvar\"\n\t\"net/http\""),
				r("util.go", `w.Write([]byte("ok\n"))`, "expvar.Handler().ServeHTTP(w, r)")},
			Want: Patched, Check: func() bool {
				b := s.Body("/health")
				return strings.Contains(b, `"cmdline"`) && strings.Contains(b, `"memstats"`)
			}},
		{Name: "function in a subpackage",
			Saves: []Replace{r("store/store.go", "\t\tm[k] = v\n\t}\n\treturn m", "\t\tm[k] = v\n\t}\n\tm[\"hot\"] = 999\n\treturn m")},
			Want:  Patched, Check: func() bool {
				for _, k := range list("top") {
					if k == "hot" {
						return true
					}
				}
				return false
			}},
		{Name: "method called through an interface (subpackage)",
			Saves: []Replace{r("store/store.go", "s.counts[key]++", "s.counts[key] += 10")},
			Want:  Patched, Check: func() bool { a, b := visits("q"), visits("q"); return a >= 0 && b-a == 10 }},
		{Name: "background goroutine's per-tick method",
			Saves: []Replace{r("main.go", "\ts.ticks++\n", "\ts.ticks += 100\n")},
			Want:  Patched, Check: func() bool { a := ticks(); time.Sleep(1300 * time.Millisecond); return ticks()-a >= 100 }},
		{Name: "anonymous struct type in a handler",
			Saves: []Replace{
				r("main.go", "Recent []string `json:\"recent\"`\n\t}{", "Recent []string `json:\"recent\"`\n\t\tHot    bool     `json:\"hot\"`\n\t}{"),
				r("main.go", "Recent: s.recent.Items(),\n\t}", "Recent: s.recent.Items(),\n\t\tHot:    true,\n\t}")},
			Want: Patched, Check: func() bool { return stat("hot") == true }},
		{Name: "new method on an existing type",
			Saves: []Replace{
				r("main.go", "Uptime: time.Since(s.started).Round(time.Second).String(),", "Uptime: s.uptime(),"),
				r("main.go", "// tick runs", "func (s *Server) uptime() string { return \"up \" + time.Since(s.started).Round(time.Second).String() }\n\n// tick runs")},
			Want: Patched, Check: func() bool { u, _ := stat("uptime").(string); return strings.HasPrefix(u, "up ") }},
		{Name: "goroutine started from a handler",
			Saves: []Replace{r("main.go", "\ts.recent.Push(name)\n", "\ts.recent.Push(name)\n\tgo func() { s.mu.Lock(); s.ticks += 1000; s.mu.Unlock() }()\n")},
			Want:  Patched, Check: func() bool {
				a := ticks()
				s.Body("/hello?name=bob")
				time.Sleep(200 * time.Millisecond)
				return ticks()-a >= 1000
			}},
		{Name: "defer/recover added to a handler",
			Saves: []Replace{r("main.go", "\tname := r.URL.Query().Get(\"name\")\n",
				"\tdefer func() {\n\t\tif e := recover(); e != nil {\n\t\t\tfmt.Fprintln(w, \"recovered:\", e)\n\t\t}\n\t}()\n\tif r.URL.Query().Get(\"name\") == \"boom\" {\n\t\tpanic(\"boom\")\n\t}\n\tname := r.URL.Query().Get(\"name\")\n")},
			Want: Patched, Check: func() bool { return strings.Contains(s.Body("/hello?name=boom"), "recovered: boom") }},
		{Name: "signature change with callers not updated",
			Saves: []Replace{r("util.go", "func sum(m map[string]int) int {\n\tt := 0", "func sum(m map[string]int, base int) int {\n\tt := base")},
			Want:  Refused},
		{Name: "new struct field",
			Saves: []Replace{r("main.go", "\tticks   int\n", "\tticks   int\n\thits    int\n")},
			Want:  Restart, Check: func() bool { return s.Body("/health") == "ok\n" }},
		{Name: "new global variable",
			Saves: []Replace{
				r("util.go", "func health(", "var banner = \"ok banner\\n\"\n\nfunc health("),
				r("util.go", `w.Write([]byte("ok\n"))`, "w.Write([]byte(banner))")},
			Want: Patched, Check: func() bool { return s.Body("/health") == "ok banner\n" }},
		{Name: "new global set by init",
			Saves: []Replace{
				r("util.go", "func health(", "var bootID = sort.SearchInts([]int{1, 2, 3}, 2)\n\nfunc health("),
				r("util.go", `w.Write([]byte("ok\n"))`, "w.Write([]byte(\"ok\" + string(rune('0'+bootID)) + \"\\n\"))")},
			Want: Patched, Check: func() bool { return s.Body("/health") == "ok1\n" }},
		{Name: "compile error",
			Saves: []Replace{r("util.go", `w.Write([]byte("ok\n"))`, "w.Write(nope)")},
			Want:  Refused},
	}
	for i := range edits {
		if !edits[i].OwnState {
			edits[i].State = func() int { return visits("alice") }
		}
	}
	RunEdits(t, s, edits)
}

// TestNewGlobal adds a package-level variable, uses it, then edits the code
// using it: the variable must keep its value across the second patch, since
// later patches link to the copy the first one loaded.
func TestNewGlobal(t *testing.T) {
	addr := freeAddr(t)
	s := Start(t, root, "./examples/server", addr, "-addr", addr)
	first := []Replace{
		{"util.go", "func health(", "var healthHits int\n\nfunc health("},
		{"util.go", `w.Write([]byte("ok\n"))`, `healthHits++; fmt.Fprintf(w, "ok %d\n", healthHits)`},
		{"util.go", "import (\n\t\"net/http\"", "import (\n\t\"fmt\"\n\t\"net/http\""},
	}
	s.Save(first, false)
	if v, d := s.Verdict(); v != Patched {
		t.Fatalf("adding the global: %s %s", v, d)
	}
	for i := 1; i <= 3; i++ {
		if got, want := s.Body("/health"), fmt.Sprintf("ok %d\n", i); got != want {
			t.Fatalf("call %d: %q, want %q", i, got, want)
		}
	}
	second := []Replace{{"util.go", `fmt.Fprintf(w, "ok %d\n", healthHits)`, `fmt.Fprintf(w, "hits %d\n", healthHits)`}}
	s.Save(second, false)
	if v, d := s.Verdict(); v != Patched {
		t.Fatalf("editing its user: %s %s", v, d)
	}
	if got := s.Body("/health"); got != "hits 4\n" {
		t.Fatalf("after the second patch: %q, want \"hits 4\\n\" (the count must carry on)", got)
	}
	s.Save(second, true)
	s.Verdict()
	s.Save(first, true)
	if v, d := s.Verdict(); v != Patched && v != NoChange {
		t.Fatalf("revert: %s %s", v, d)
	}
}
