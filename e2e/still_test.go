//go:build e2e

package e2e

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestStillRunning changes functions that never return, and ones that only
// happen to run: hgo names the first after a moment, and no others.
func TestStillRunning(t *testing.T) {
	type version struct{ handler, tick, loop, start string }
	prog := func(v version) map[string]string {
		return map[string]string{"main.go": fmt.Sprintf(`package main

import (
	"fmt"
	"net/http"
	"os"
	"time"
)

var ticks = make(chan string, 1)

func handler(w http.ResponseWriter, r *http.Request) { fmt.Fprintln(w, %q) }

func tick(s string) {
	select {
	case ticks <- s + %q:
	default:
	}
}

func loop(n int) {
	for {
		tick(%q)
		time.Sleep(time.Duration(n) * time.Millisecond)
	}
}

func later(n int) { time.Sleep(time.Hour); loop(n) }

func main() {
	go %s
	http.HandleFunc("/", handler)
	http.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) { go loop(5) })
	http.HandleFunc("/tick", func(w http.ResponseWriter, r *http.Request) { <-ticks; fmt.Fprint(w, <-ticks) })
	panic(http.ListenAndServe(os.Args[1], nil))
}
`, v.handler, v.tick, v.loop, v.start)}
	}
	v := version{"h1", "t1", "l1", "loop(5)"}
	dir, addr := t.TempDir(), freeAddr(t)
	writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n"})
	writeFiles(t, dir, prog(v))
	s := StartFlags(t, dir, ".", addr, []string{"-json"}, addr)
	nextEvent(t, s, "building")
	nextEvent(t, s, "watching")
	s.waitServing()

	patch := func(want string) event {
		t.Helper()
		save(t, s, prog(v))
		e := nextEvent(t, s, "patched")
		if !slices.Contains(e.Functions, want) {
			t.Fatalf("patched %q, want %s", e.Functions, want)
		}
		return e
	}
	quiet := func(what string) {
		t.Helper()
		select {
		case l := <-s.events:
			t.Errorf("%s: %s", what, l)
		case <-time.After(3 * time.Second):
		}
	}
	still := func(want ...string) {
		t.Helper()
		if e := nextEvent(t, s, "still_running"); !slices.Equal(e.Functions, want) {
			t.Errorf("still running: %q, want %q", e.Functions, want)
		}
	}

	v.loop = "l2"
	patch("main.loop")
	still("main.loop")
	if got := s.Body("/tick"); got != "l1t1" {
		t.Errorf("the loop says %q, want l1t1", got)
	}
	if want := "\nhgo ! main.loop still runs its old code; the new one is used the next time it is called\n"; !strings.Contains(s.Log(), want) {
		t.Errorf("no line %q:\n%s", want, s.Log())
	}
	v.tick = "t2"
	patch("main.tick")
	quiet("what a loop calls")
	if got := s.Body("/tick"); got != "l1t2" {
		t.Errorf("the loop says %q, want l1t2", got)
	}

	stop, done := make(chan bool), make(chan bool)
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				s.Get("/")
			}
		}
	}()
	v.handler = "h2"
	patch("main.handler")
	quiet("a handler that is called all the time")
	close(stop)
	<-done

	// What the compiler makes for a go statement runs on too, but nobody wrote it.
	v.start = "later(5)"
	patch("main.main")
	still("main.main")

	v.loop = "l3"
	patch("main.loop")
	s.Get("/loop") // the new code
	quiet("a function that somebody called again")

	v.loop = "l4"
	patch("main.loop")
	files := prog(v)
	files["main.go"] += "\n// A comment.\n"
	save(t, s, files)
	nextEvent(t, s, "unchanged")
	quiet("after another save")
}
