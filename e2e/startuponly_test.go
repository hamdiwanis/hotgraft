//go:build e2e

package e2e

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestStartupOnly changes functions that ran when the program started: hgo
// names those that nothing calls again, and no others.
func TestStartupOnly(t *testing.T) {
	// The program shows what its functions said the last time they were called.
	const main = `package main

import (
	"fmt"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/hamdiwanis/hotgraft/reload"
)

var said sync.Map

func say(who, what string) { said.Store(who, what) }

var limit = initial()

func initial() int { say("initial", "1"); return 1 }

func routes(mux *http.ServeMux) {
	say("routes", "1")
	mux.HandleFunc("/", home)
	route(mux)
}

func route(mux *http.ServeMux) {
	say("route", "1")
	mux.HandleFunc("/said", func(w http.ResponseWriter, r *http.Request) {
		what, _ := said.Load(r.FormValue("by"))
		fmt.Fprint(w, what)
	})
	mux.HandleFunc("/closure", func(w http.ResponseWriter, r *http.Request) { say("closure", "1") })
}

func home(w http.ResponseWriter, r *http.Request) { say("home", "1") }

func templates() { say("templates", "1") }

func warm(i int) { say("warm", "1") }

func tick() { say("tick", "1") }

func work() { say("work", "1") }

func shutdown() { say("shutdown", "1") }

func serve(mux *http.ServeMux) error {
	say("serve", "1")
	go func() {
		for {
			tick()
			time.Sleep(10 * time.Millisecond)
		}
	}()
	err := http.ListenAndServe(os.Args[1], mux)
	shutdown()
	return err
}

func main() {
	mux := http.NewServeMux()
	routes(mux)
	for i := range 3 {
		warm(i)
	}
	templates()
	reload.OnPatch(func(reload.Patch) { templates() })
	go work()
	panic(serve(mux))
}
`
	dir, addr := t.TempDir(), freeAddr(t)
	const module = "github.com/hamdiwanis/hotgraft"
	writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n\nrequire " + module + " v0.0.0\n\nreplace " + module + " => " + filepath.ToSlash(root) + "\n"})
	files := map[string]string{"main.go": main}
	writeFiles(t, dir, files)
	s := StartFlags(t, dir, ".", addr, []string{"-json"}, addr)
	nextEvent(t, s, "building")
	nextEvent(t, s, "watching")
	s.waitServing()

	for _, tc := range []struct {
		name string
		only bool   // called at startup
		page string // calls it
	}{
		{"initial", true, ""}, {"routes", true, ""}, {"route", true, ""}, {"warm", true, ""},
		{"home", false, "/"}, {"closure", false, "/closure"}, {"templates", false, ""}, {"tick", false, ""}, {"work", false, ""}, {"shutdown", false, ""},
		{"serve", true, ""}, // the last: from here on, main is in old code
	} {
		old, edited := fmt.Sprintf("say(%q, \"1\")", tc.name), fmt.Sprintf("say(%q, \"2\")", tc.name)
		files["main.go"] = strings.Replace(files["main.go"], old, edited, 1)
		save(t, s, files)
		e := nextEvent(t, s, "patched")
		f, want := "main."+tc.name, []string(nil)
		if tc.name == "closure" { // in route, which hgo names as patched too
			f = "main.route.func2"
		}
		if !slices.Contains(e.Functions, f) {
			t.Fatalf("patched %q, want %s", e.Functions, f)
		} else if tc.only {
			want = []string{f}
		}
		if e.StartupOnly == nil || !slices.Equal(e.StartupOnly, want) {
			t.Errorf("%s: only called at startup: %q, want %q", tc.name, e.StartupOnly, want)
		}
		if tc.page != "" {
			s.Get(tc.page)
		}
		if tc.only || tc.name == "work" || tc.name == "shutdown" {
			continue
		}
		waitFor(t, tc.name+" runs", func() bool { return s.Body("/said?by="+tc.name) == "2" })
	}
	// serve runs on in its old code, which goes without saying now.
	select {
	case l := <-s.events:
		t.Errorf("more to say: %s", l)
	case <-time.After(3 * time.Second):
	}
	only := []string{"initial", "routes", "route", "warm", "serve"}
	for _, name := range only {
		if got := s.Body("/said?by=" + name); got != "1" {
			t.Errorf("%s ran again: %q", name, got)
		}
		if line := "\n      main." + name + " is only called at startup: reload.OnPatch or hgo restart runs the new code\n"; !strings.Contains(s.Log(), line) {
			t.Errorf("no line %q", line)
		}
	}
	if n := strings.Count(s.Log(), "only called at startup"); n != len(only) {
		t.Errorf("hgo said it %d times, want %d", n, len(only))
	}
}
