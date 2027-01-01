//go:build unix

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// The tests of a package run again after each save, in the same process if
// hgo patches it.
const testTimeout = "3m"

type tests struct {
	*walk
	two [2]*tester
}

type tester struct {
	*walk
	checkout string
	flags    []string
	hgo      *process
}

func newTests(w *walk) *tests {
	return &tests{w, [2]*tester{
		{walk: w, checkout: "plain", flags: []string{"-struct-fields=false"}},
		{walk: w, checkout: "structs"},
	}}
}

func (s *tests) both(f func(int, *tester) error) error {
	var errs [2]error
	var wg sync.WaitGroup
	for i, x := range s.two {
		wg.Go(func() { errs[i] = f(i, x) })
	}
	wg.Wait()
	return errors.Join(errs[:]...)
}

func (s *tests) stop() {
	_ = s.both(func(_ int, x *tester) error { x.hgo.stop(); x.hgo = nil; return nil })
}

func (s *tests) start(commit string) error {
	s.stop()
	return s.both(func(_ int, x *tester) error {
		err := x.walk.checkout(x.checkout, commit)
		if err == nil {
			x.hgo, _, err = x.launch(x.checkout, x.flags)
		}
		return err
	})
}

// launch starts hgo test in a checkout and returns what the first run gave.
func (w *walk) launch(checkout string, flags []string) (*process, results, error) {
	args := append([]string{"test", "-json", "-timeout", testTimeout}, flags...)
	env, err := w.testEnv(checkout)
	if err != nil {
		return nil, nil, err
	}
	p, err := launch(filepath.Join(w.dir, checkout, w.module), env, true, w.hgo, append(args, w.mode)...)
	if err != nil {
		return nil, nil, err
	}
	r, err := p.run()
	if err != nil {
		p.stop()
		return nil, nil, err
	}
	return p, r, nil
}

// testEnv makes an empty data folder for the tests of a checkout: those of two
// run at the same time.
func (w *walk) testEnv(checkout string) ([]string, error) {
	data := filepath.Join(w.dir, "data-"+checkout)
	return w.expand(w.env, 0, data), errors.Join(os.RemoveAll(data), os.MkdirAll(data, 0o755))
}

// results has what go test -json says of each test, once for each round: pass,
// fail or skip. That of the package as a whole has no name.
type results map[string][]string

// of returns what a test gave in a round, or nothing if it didn't end.
func (r results) of(test string, round int) string {
	if round < len(r[test]) {
		return r[test][round]
	}
	return ""
}

func (r results) add(line string) (end bool) {
	var e struct{ Action, Test string }
	if json.Unmarshal([]byte(line), &e) != nil {
		return false // the output of the go command
	}
	switch e.Action {
	case "pass", "fail", "skip":
		r[e.Test] = append(r[e.Test], e.Action)
		return e.Test == ""
	}
	return false
}

// run reads to the end of a run.
func (p *process) run() (results, error) {
	r := results{}
	timeout := time.After(buildLimit)
	for {
		select {
		case l, ok := <-p.stdout:
			if !ok {
				return nil, fmt.Errorf("hgo ended:\n%s", tail(p.output(), 3000))
			}
			if r.add(l) {
				return r, nil
			}
		case l := <-p.stderr:
			if strings.HasPrefix(l, "hgo ✗ ") {
				return nil, fmt.Errorf("%s", tail(p.output(), 3000))
			}
		case <-timeout:
			return nil, fmt.Errorf("the tests don't end:\n%s", tail(p.output(), 3000))
		}
	}
}

func (s *tests) save(commit string) (plain, structs outcome, err error) {
	for _, x := range s.two {
		if x.hgo == nil {
			return plain, structs, errNotRunning
		}
	}
	var out [2]outcome
	var got [2]results
	if err := s.both(func(i int, x *tester) (err error) {
		out[i], got[i], err = x.save(commit)
		return err
	}); err != nil {
		return out[0], out[1], err
	}
	if out[0].What != patched && out[1].What != patched {
		return out[0], out[1], nil
	}
	if err := s.checkout("fresh", commit); err != nil {
		return out[0], out[1], err
	}
	want, err := s.goTest("1")
	if err != nil {
		return out[0], out[1], err
	}
	var twice, unpatched results
	for i := range s.two {
		if out[i].What != patched {
			continue
		}
		differ := differences(got[i], want)
		if len(differ) > 0 && twice == nil {
			// Without hgo, but twice in one process, and with hgo in a new one.
			if twice, err = s.goTest("2"); err != nil {
				return out[0], out[1], err
			}
			p, r, err := s.launch("fresh", nil)
			if err != nil {
				return out[0], out[1], err
			}
			p.stop()
			unpatched = r
		}
		for _, t := range differ {
			text := fmt.Sprintf("%s: patched %s, new %s", t, or(got[i].of(t, 0)), or(want.of(t, 0)))
			if excused(t, got[i], want, twice, unpatched) {
				out[i].Excused = append(out[i].Excused, text)
				continue
			}
			out[i].Wrong = append(out[i].Wrong, text+"\n"+s.two[i].about(t))
		}
	}
	return out[0], out[1], nil
}

// excused reports whether the patch isn't why a test gave something else than
// in a new process: it gives the same in the second round of a process without
// a patch, where it may not run at all because one before it crashes then. Or
// its name has an address, the time or a folder in it, and is never the same.
// Which part of a test fails can change too, if all of it does.
func excused(test string, got, want, twice, unpatched results) bool {
	g := got.of(test, 0)
	parent, _, part := strings.Cut(test, "/")
	switch second := 1; {
	case g == unpatched.of(test, 0) && g != "":
		return true
	case part && got.of(parent, 0) == "fail" && twice.of(parent, second) == "fail":
		return true
	case len(twice[test]) > 0:
		if test == "" { // both rounds together
			second = 0
		}
		return g == twice.of(test, second)
	case g == "": // it ran in only one of the new processes
		return true
	}
	return g != "fail" && part && !slices.Equal(want.below(parent), unpatched.below(parent))
}

// below names the tests below another one.
func (r results) below(test string) []string {
	var out []string
	for t := range r {
		if strings.HasPrefix(t, test+"/") {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return out
}

func or(s string) string {
	if s == "" {
		return "didn't run"
	}
	return s
}

// differences names the tests with another result. The package's only counts
// if no test says why.
func differences(a, b results) []string {
	var d []string
	for t := range a {
		if t != "" && a.of(t, 0) != b.of(t, 0) {
			d = append(d, t)
		}
	}
	for t := range b {
		if _, ok := a[t]; !ok {
			d = append(d, t)
		}
	}
	if len(d) == 0 && a.of("", 0) != b.of("", 0) {
		d = append(d, "")
	}
	slices.Sort(d)
	return d
}

// about returns what a test printed, from the end of the log.
func (x *tester) about(test string) string {
	var out strings.Builder
	for l := range strings.Lines(x.hgo.output()) {
		var e struct{ Action, Test, Output string }
		if json.Unmarshal([]byte(l), &e) == nil && e.Action == "output" && e.Test == test {
			out.WriteString(e.Output)
		}
	}
	return tail(out.String(), 1500)
}

func (w *walk) goTest(count string) (results, error) {
	env, err := w.testEnv("fresh")
	if err != nil {
		return nil, err
	}
	p, err := launch(filepath.Join(w.dir, "fresh", w.module), env, true, "go", "test", "-json", "-vet=off", "-timeout", testTimeout, "-count", count, w.mode)
	if err != nil {
		return nil, err
	}
	defer p.stop()
	go func() {
		for range p.stderr {
		}
	}()
	r := results{}
	for l := range p.stdout {
		if r.add(l) {
			return r, nil
		}
	}
	return nil, fmt.Errorf("go test: %s", tail(p.output(), 2000))
}

func (x *tester) save(commit string) (o outcome, r results, err error) {
	if err := x.hgo.while(func() error { return x.walk.checkout(x.checkout, commit) }); err != nil {
		return o, nil, err
	}
	began := time.Now()
	timeout := time.After(3 * time.Minute)
	for o.What == "" {
		select {
		case l, ok := <-x.hgo.stderr:
			text, hgo := strings.CutPrefix(l, "hgo ")
			switch {
			case !ok:
				return o, nil, fmt.Errorf("hgo ended:\n%s", tail(x.hgo.output(), 3000))
			case !hgo:
			case strings.HasPrefix(text, "✓ patched"):
				o.What = patched
				f := strings.Fields(text)
				if d, err := time.ParseDuration(f[len(f)-1]); err == nil {
					o.Ms = float64(d.Milliseconds())
				}
			case strings.HasPrefix(text, "· saved, no "):
				o.What = unchanged
				return o, nil, nil
			case strings.HasPrefix(text, "↻ "):
				o.What = restarted
				o.Reasons = x.reasons()
			case strings.HasPrefix(text, "● "):
				return o, nil, errEnded
			case strings.HasPrefix(text, "✗ "):
				time.Sleep(200 * time.Millisecond) // for the details
				return o, nil, fmt.Errorf("%s", tail(x.hgo.output(), 3000))
			}
		case <-timeout:
			return o, nil, fmt.Errorf("hgo said nothing:\n%s", tail(x.hgo.output(), 3000))
		}
	}
	if r, err = x.hgo.run(); err != nil {
		return o, nil, fmt.Errorf("after %s: %w", o.What, err)
	}
	if o.What == restarted {
		o.Ms = float64(time.Since(began).Milliseconds())
	}
	o.Ran = len(r) - 1
	return o, r, nil
}

// reasons reads the indented lines after the message that hgo restarts.
func (x *tester) reasons() []string {
	var out []string
	for l := range x.hgo.stderr {
		if !strings.HasPrefix(l, "      ") {
			break
		}
		out = append(out, strings.TrimSpace(l))
	}
	return out
}
