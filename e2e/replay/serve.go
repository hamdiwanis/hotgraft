//go:build unix

package main

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	buildLimit = 10 * time.Minute // the first build compiles all dependencies
	startLimit = 60 * time.Second
)

// servers is a server in its two versions, each with a port and a data folder.
type servers struct {
	*walk
	two [2]*server
}

type server struct {
	*walk
	checkout string
	flags    []string
	port     int
	hgo      *process
	answers  []string // to the last round of requests
	silent   error    // why it gave none
}

func newServers(w *walk) *servers {
	return &servers{w, [2]*server{
		{walk: w, checkout: "plain", port: w.port, flags: []string{"-struct-fields=false"}},
		{walk: w, checkout: "structs", port: w.port + 1},
	}}
}

// both does something with the two versions at the same time.
func (s *servers) both(f func(*server) error) error {
	var errs [2]error
	var wg sync.WaitGroup
	for i, x := range s.two {
		wg.Go(func() { errs[i] = f(x) })
	}
	wg.Wait()
	return errors.Join(errs[:]...)
}

func (s *servers) stop() {
	_ = s.both(func(x *server) error { x.hgo.stop(); x.hgo = nil; return nil })
}

func (s *servers) start(commit string) error {
	s.stop()
	return s.both(func(x *server) error { return x.start(commit) })
}

func (x *server) data() string { return filepath.Join(x.walk.dir, "data-"+x.checkout) }

// expand fills in what differs between the versions.
func (w *walk) expand(list []string, port int, data string) []string {
	r := strings.NewReplacer("{port}", strconv.Itoa(port), "{data}", data)
	out := slices.Clone(list)
	for i := range out {
		out[i] = r.Replace(out[i])
	}
	return out
}

func (x *server) start(commit string) error {
	if err := x.walk.checkout(x.checkout, commit); err != nil {
		return err
	}
	if err := errors.Join(os.RemoveAll(x.data()), x.fill(x.data(), x.port)); err != nil {
		return err
	}
	args := append([]string{"run", "-json"}, x.flags...)
	args = append(append(args, x.main), x.expand(x.args, x.port, x.data())...)
	var err error
	x.hgo, err = launch(filepath.Join(x.dir, x.checkout, x.module), x.expand(x.env, x.port, x.data()), true, x.walk.hgo, args...)
	if err != nil {
		return err
	}
	go func(c chan string) { // the log has it
		for range c {
		}
	}(x.hgo.stderr)
	if e, err := x.hgo.wait(buildLimit, "watching", "compile_error", "error", "waiting", "exited"); err != nil {
		return err
	} else if e.Event != "watching" {
		return fmt.Errorf("%s: %s", e.Event, tail(x.hgo.output(), 3000))
	}
	x.answers, err = x.first(x.port, x.data())
	if err != nil {
		return fmt.Errorf("%w\n%s", err, tail(x.hgo.output(), 3000))
	}
	// The first round may have filled caches, and a program that just started
	// is not what someone edits.
	x.answers, err = x.round(x.port, x.data())
	return err
}

// fill makes a data folder with the files that the program needs.
func (w *walk) fill(data string, port int) error {
	if err := os.MkdirAll(data, 0o755); err != nil {
		return err
	}
	for file, text := range w.config {
		if err := os.WriteFile(filepath.Join(data, file), []byte(w.expand([]string{text}, port, data)[0]), 0o644); err != nil {
			return err
		}
	}
	return nil
}

func (s *servers) save(commit string) (plain, structs outcome, err error) {
	for _, x := range s.two {
		if x.hgo == nil {
			return plain, structs, errNotRunning
		}
	}
	var out [2]outcome
	err = s.both(func(x *server) error {
		i := slices.Index(s.two[:], x)
		var err error
		out[i], err = x.save(commit)
		return err
	})
	if err != nil {
		return out[0], out[1], err
	}
	for i, x := range s.two {
		if out[i].What != patched {
			continue
		}
		if i == 1 && out[0].What == patched && slices.Equal(x.answers, s.two[0].answers) {
			out[1].Wrong = out[0].Wrong
			continue
		}
		if out[i].Wrong, err = x.compare(commit); err != nil {
			return out[0], out[1], err
		}
	}
	return out[0], out[1], nil
}

func (x *server) save(commit string) (o outcome, err error) {
	if err := x.hgo.while(func() error { return x.walk.checkout(x.checkout, commit) }); err != nil {
		return o, err
	}
	e, err := x.hgo.wait(2*time.Minute, "patched", "unchanged", "restarting", "compile_error", "refused", "error", "crashed", "exited")
	if err != nil {
		return o, err
	}
	switch e.Event {
	case "patched":
		o.What, o.Ms, o.Startup = patched, e.Ms, e.Startup
	case "unchanged":
		o.What = unchanged
		return o, nil
	case "restarting":
		o.What, o.Reasons = restarted, e.Reasons
		began := e.Time
		e, err := x.hgo.wait(buildLimit, "watching", "compile_error", "error", "waiting", "exited")
		if err != nil {
			return o, err
		}
		if e.Event != "watching" {
			return o, fmt.Errorf("%s while restarting: %s", e.Event, tail(x.hgo.output(), 2000))
		}
		o.Ms = float64(e.Time.Sub(began).Milliseconds())
	default:
		return o, fmt.Errorf("%s: %s", e.Event, tail(x.hgo.output(), 2000))
	}
	// A new start gets these files too, and then the same requests.
	if o.What == patched {
		if err := copyData(x.before(), x.data()); err != nil {
			return o, err
		}
	}
	round := x.round
	if o.What == restarted {
		round = x.first
	}
	answers, err := round(x.port, x.data())
	if err != nil {
		if o.What == patched { // compare says whether a new start answers
			x.answers, x.silent = nil, err
			return o, nil
		}
		return o, fmt.Errorf("after the restart: %w\n%s", err, tail(x.hgo.output(), 3000))
	}
	o.Ran = len(answers)
	o.Visible = !slices.Equal(answers, x.answers)
	x.answers = answers
	return o, nil
}

func (x *server) before() string { return x.data() + "-before" }

// compare starts the program anew and says which answers are not those that
// the patched program gave.
func (x *server) compare(commit string) ([]string, error) {
	if err := x.walk.checkout("fresh", commit); err != nil {
		return nil, err
	}
	bin := filepath.Join(x.dir, "program")
	module := filepath.Join(x.dir, "fresh", x.module)
	if _, err := command(module, "go", "build", "-o", bin, x.main); err != nil {
		return nil, err
	}
	start := func(port int) ([]string, error) {
		data := filepath.Join(x.dir, "data-fresh")
		if err := errors.Join(copyData(data, x.before()), x.fill(data, port)); err != nil {
			return nil, err
		}
		p, err := launch(module, x.expand(x.env, port, data), false, bin, x.expand(x.args, port, data)...)
		if err != nil {
			return nil, err
		}
		defer p.stop()
		answers, err := x.first(port, data)
		if err != nil {
			return nil, fmt.Errorf("a new start of %s: %w\n%s", commit[:9], err, tail(p.output(), 3000))
		}
		return answers, nil
	}
	want, err := start(x.walk.port + 2)
	if err != nil || slices.Equal(want, x.answers) {
		return nil, err
	}
	if x.answers == nil {
		return []string{fmt.Sprintf("the patched program does not answer: %v\n%s", x.silent, tail(x.hgo.output(), 5000))}, nil
	}
	again, err := start(x.walk.port + 3)
	if err != nil {
		return nil, err
	}
	var wrong []string
	for i := range want {
		if equal(want[i], again[i]) && !equal(want[i], x.answers[i]) {
			wrong = append(wrong, x.requests[i].String()+"\n"+difference(x.answers[i], want[i]))
		}
	}
	return wrong, nil
}

// equal compares two answers. The order of their words doesn't count, since
// some programs list what is in a map.
func equal(a, b string) bool {
	words := func(s string) []string {
		w := strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		slices.Sort(w)
		return w
	}
	return a == b || slices.Equal(words(a), words(b))
}

// difference shows the first line that differs.
func difference(got, want string) string {
	g, w := strings.Split(got, "\n"), strings.Split(want, "\n")
	i := 0
	for i < len(g) && i < len(w) && g[i] == w[i] {
		i++
	}
	at := func(l []string, other []string) string {
		if i >= len(l) {
			return "(nothing)"
		}
		s, o := l[i], ""
		if i < len(other) {
			o = other[i]
		}
		k := 0
		for k < len(s) && k < len(o) && s[k] == o[k] {
			k++
		}
		k = max(0, k-60)
		return s[k:min(len(s), k+240)]
	}
	return "patched: " + at(g, w) + "\nnew:     " + at(w, g)
}

func copyData(to, from string) error {
	if err := os.RemoveAll(to); err != nil {
		return err
	}
	return os.CopyFS(to, os.DirFS(from))
}

// request is one that the program gets in each round.
type request struct {
	method, path, body string
	header             []string // "Name: value"
	save               string   // what the first group of this regular expression matches is {saved} from then on
}

func (r request) String() string { return cmp.Or(r.method, "GET") + " " + r.path }

var browser = &http.Client{
	Timeout:       20 * time.Second,
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// first waits until a program that was just started is ready for a round.
func (w *walk) first(port int, data string) ([]string, error) {
	for began := time.Now(); ; time.Sleep(50 * time.Millisecond) {
		r, err := browser.Get("http://127.0.0.1:" + strconv.Itoa(port) + w.requests[0].path)
		if err == nil {
			r.Body.Close()
			if r.StatusCode < 500 {
				break
			}
			err = errors.New(r.Status)
		}
		if time.Since(began) > startLimit {
			return nil, fmt.Errorf("no answer: %w", err)
		}
	}
	time.Sleep(w.settle)
	return w.round(port, data)
}

// round sends the requests, and returns the answers without what always
// differs.
func (w *walk) round(port int, data string) ([]string, error) {
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	saved := ""
	var answers []string
	for _, q := range w.requests {
		fill := strings.NewReplacer("{saved}", saved, "{port}", strconv.Itoa(port))
		r, err := http.NewRequest(cmp.Or(q.method, "GET"), base+fill.Replace(q.path), strings.NewReader(fill.Replace(q.body)))
		if err != nil {
			return nil, err
		}
		for _, h := range q.header {
			k, v, _ := strings.Cut(fill.Replace(h), ": ")
			r.Header.Set(k, v)
		}
		a, err := browser.Do(r)
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(a.Body, 1<<20))
		a.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", q, err)
		}
		if q.save != "" {
			all := strings.Join(a.Header.Values("Set-Cookie"), "\n") + "\n" + string(b)
			if m := regexp.MustCompile(q.save).FindStringSubmatch(all); m != nil {
				saved = m[1]
			}
		}
		text := fmt.Sprintf("%d %s\n%s", a.StatusCode, a.Header.Get("Content-Type"), b)
		text = strings.ReplaceAll(strings.ReplaceAll(text, strconv.Itoa(port), "PORT"), data, "DATA")
		for _, x := range varies {
			text = x.ReplaceAllString(text, "#")
		}
		answers = append(answers, text)
	}
	return answers, nil
}

// varies matches times, durations, random names and hashes, a count that ntfy
// writes to its data only now and then, how much nats-server has used a cache
// since it started, and how large the database files of memos have become.
var varies = []*regexp.Regexp{
	regexp.MustCompile(`"(num_cache|num_matches|cache_hit_rate|max_fanout|avg_fanout)":\s*[\d.]+`),
	regexp.MustCompile(`"(localStorageBytes|sizeBytes)":\s*"\d+"`),
	regexp.MustCompile(`"messages(_remaining)?":\s*\d+`),
	regexp.MustCompile(`"duration":\s*\d+`),
	regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d(:\d\d)?(\.\d+)?(Z|[+-]\d\d:?\d\d)?`),
	regexp.MustCompile(`\d\d:\d\d:\d\d( GMT)?`),
	regexp.MustCompile(`[0-9A-Za-z_-]{20,}`),
	regexp.MustCompile(`\b[0-9a-f-]{12,}\b`),
	regexp.MustCompile(`\b\d+(\.\d+)?(ns|µs|ms|s)\b`),
	regexp.MustCompile(`\b\d{10,}\b`),
}
