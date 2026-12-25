package main

import (
	"bufio"
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// What can come out when a program is saved.
const (
	same      = "same"        // the patched program did what a fresh start does
	varies    = "varies"      // no two fresh starts do the same
	skipped   = "skipped"     // main never starts, or expected.txt says so
	restarted = "restarted"   // hgo restarted it
	refused   = "refused"     // hgo does not run it
	different = "different"   // the patched program did something else
	broken    = "not checked" // it did not get that far
)

var kinds = []string{same, varies, skipped, restarted, refused, different, broken}

type outcome struct {
	kind    string
	reasons []string // hgo's, or what went wrong
	details string   // for the report, if it's a failure
}

func (o outcome) String() string {
	if len(o.reasons) == 0 {
		return o.kind
	}
	return o.kind + ": " + strings.Join(o.reasons, "; ")
}

const (
	buildLimit = 10 * time.Minute // the first programs compile the standard library
	runLimit   = 2 * time.Minute  // most take less than a second
)

//go:embed testdata/host.go
var hostSource string

// trial is one program in a module of its own.
type trial struct {
	program
	goBin, hgo string
	language   string // go1.27
	dir        string

	versions
	fresh *result // of start
}

// result is what a program did after its main function was called.
type result struct {
	main   bool // it was called
	output string
	code   int
}

// save runs the program under hgo, saves it, and compares what it does then
// with a fresh start.
func (t *trial) save(mode string) outcome {
	fail := func(err error, details string) outcome {
		return outcome{broken, []string{err.Error()}, details}
	}
	if err := t.prepare(); err != nil {
		return fail(err, "")
	}
	first := t.all
	if mode == "new" {
		first = t.empty
	}
	patched := filepath.Join(t.dir, "patched")
	if err := errors.Join(os.RemoveAll(patched), t.write(first)); err != nil {
		return fail(err, "")
	}
	h, err := t.startHgo("GOTEST_PATCHED=" + patched)
	if err != nil {
		return fail(err, "")
	}
	defer h.stop()

	switch e, err := h.wait(buildLimit, "watching", "error", "compile_error"); {
	case err != nil:
		return fail(err, h.output.String())
	case e.Event == "error":
		return outcome{refused, []string{e.Message}, ""}
	case e.Event != "watching":
		return fail(fmt.Errorf("hgo: %s", e), h.output.String())
	}
	if err := h.ready(); err != nil {
		if fresh, err := t.start(); err == nil && !fresh.main {
			return outcome{kind: skipped, reasons: []string{"its main function is never called"}}
		}
		return fail(err, h.output.String())
	}
	if err := t.write(t.saved); err != nil {
		return fail(err, "")
	}
	switch e, err := h.wait(buildLimit, "patched", "restarting", "unchanged", "refused", "error", "compile_error", "exited"); {
	case err != nil:
		return fail(err, h.output.String())
	case e.Event == "restarting":
		return outcome{restarted, e.Reasons, ""}
	case e.Event != "patched" && e.Event != "unchanged": // some programs compile to nothing
		return fail(fmt.Errorf("hgo: %s", e), h.output.String())
	}
	if err := os.WriteFile(patched, nil, 0o644); err != nil {
		return fail(err, "")
	}
	got := result{main: true}
	e, err := h.wait(runLimit, "exited", "restarting", "error")
	if err == nil && e.Event == "exited" {
		got.code, err = e.Code, h.end()
	} else if err == nil {
		err = fmt.Errorf("hgo: %s", e)
	}
	h.stop() // if it still runs
	got.output = clean(h.output.String())
	want, err2 := t.start()
	if err2 != nil {
		return fail(fmt.Errorf("the fresh start: %w", err2), "")
	}
	if err != nil {
		return outcome{different, []string{"the patched program does not end: " + err.Error()}, t.compare(first, got, want)}
	}
	if got == want {
		return outcome{kind: same}
	}
	again, err := t.run()
	if err != nil {
		return fail(fmt.Errorf("the fresh start: %w", err), "")
	}
	if again != want && (got.code == want.code || got.code == again.code) {
		return outcome{kind: varies}
	}
	return outcome{different, []string{"the patched program did something else than a fresh start"}, t.compare(first, got, want)}
}

// prepare makes the module.
func (t *trial) prepare() (err error) {
	if t.empty != "" {
		return nil
	}
	if t.versions, err = instrument(t.src); err != nil {
		return err
	}
	if err := errors.Join(os.RemoveAll(t.dir), os.MkdirAll(filepath.Join(t.dir, "host"), 0o755)); err != nil {
		return err
	}
	for name, src := range t.more {
		err = errors.Join(err, os.WriteFile(filepath.Join(t.dir, name), []byte(src), 0o644))
	}
	return errors.Join(err,
		os.WriteFile(filepath.Join(t.dir, "go.mod"), []byte("module example.com/app\n\ngo "+strings.TrimPrefix(t.language, "go")+"\n"), 0o644),
		os.WriteFile(filepath.Join(t.dir, "host", "host.go"), []byte(hostSource), 0o644))
}

// write saves the program, in one step, as many editors do.
func (t *trial) write(src string) error {
	file := filepath.Join(t.dir, filepath.Base(t.name))
	if err := os.WriteFile(file+"~", []byte(src), 0o644); err != nil {
		return err
	}
	return os.Rename(file+"~", file)
}

// command runs in the program's folder, with the same environment everywhere.
func (t *trial) command(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.Dir = t.dir
	for _, v := range os.Environ() {
		if !strings.HasPrefix(v, "HOTGRAFT") && !strings.HasPrefix(v, "GOFLAGS=") {
			c.Env = append(c.Env, v)
		}
	}
	c.Env = append(c.Env, "GOTOOLCHAIN=local", "GOWORK=off", "GOMAXPROCS=2", "NO_COLOR=1")
	c.Env = append(c.Env, t.env...)
	c.WaitDelay = 10 * time.Second // for a process it left behind with its output
	return c
}

// start builds the program as hgo does and runs it, only once for both modes.
func (t *trial) start() (result, error) {
	if t.fresh != nil {
		return *t.fresh, nil
	}
	if err := t.write(t.saved); err != nil {
		return result{}, err
	}
	args := slices.Concat([]string{"build", "-o", t.freshBin(), "-gcflags=all=" + build.DevGCFlags}, t.flags, []string{"."})
	if out, err := t.command(t.goBin, args...).CombinedOutput(); err != nil {
		return result{}, fmt.Errorf("%w\n%s", err, out)
	}
	r, err := t.run()
	if err == nil {
		t.fresh = &r
	}
	return r, err
}

func (t *trial) freshBin() string { return filepath.Join(t.dir, "fresh.exe") }

// run starts the program without hgo.
func (t *trial) run() (result, error) {
	c := t.command(t.freshBin(), t.args...)
	var out buffer
	c.Stdout, c.Stderr = &out, &out
	if err := c.Start(); err != nil {
		return result{}, err
	}
	late := time.AfterFunc(runLimit, func() { c.Process.Kill() })
	err := c.Wait()
	if !late.Stop() {
		return result{}, fmt.Errorf("it does not end within %v", runLimit)
	}
	if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
		return result{}, err
	}
	return result{strings.Contains(out.String(), "@@START"), clean(out.String()), c.ProcessState.ExitCode()}, nil
}

// hgoRun is an hgo run -json.
type hgoRun struct {
	cmd    *exec.Cmd
	output buffer     // what the program and hgo print
	events chan event // closed when hgo prints no more
	pid    int        // the program's
	ended  bool
}

// event is what hgo -json says (docs/guide/cli.md).
type event struct {
	Event   string
	PID     int
	Code    int
	Message string
	Reasons []string
	json    string
}

func (e event) String() string { return e.json }

func (t *trial) startHgo(env string) (*hgoRun, error) {
	args := slices.Concat([]string{"run", "-json", "-go", t.goBin}, t.flags, []string{"."}, t.args)
	h := &hgoRun{cmd: t.command(t.hgo, args...), events: make(chan event, 100)}
	h.cmd.Env = append(h.cmd.Env, env)
	h.cmd.Stderr = &h.output
	out, err := h.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := h.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		defer close(h.events)
		lines := bufio.NewReader(out)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			e := event{json: strings.TrimSpace(line)}
			if err := json.Unmarshal([]byte(line), &e); err != nil {
				e.Event, e.Message = "error", "not an event: "+e.json
			}
			h.events <- e
		}
	}()
	return h, nil
}

// wait returns the next event of one of these kinds.
func (h *hgoRun) wait(limit time.Duration, kinds ...string) (event, error) {
	late := time.After(limit)
	for {
		select {
		case e, ok := <-h.events:
			if !ok {
				return event{}, fmt.Errorf("hgo ended without saying %s", strings.Join(kinds, ", "))
			}
			if e.Event == "watching" {
				h.pid = e.PID
			}
			if slices.Contains(kinds, e.Event) {
				return e, nil
			}
		case <-late:
			return event{}, fmt.Errorf("hgo did not say %s within %v", strings.Join(kinds, ", "), limit)
		}
	}
}

// ready waits until main waits for the save: the program's init functions may
// take their time.
func (h *hgoRun) ready() error {
	for late := time.Now().Add(runLimit); time.Now().Before(late); time.Sleep(2 * time.Millisecond) {
		if strings.Contains(h.output.String(), "@@READY\n") {
			return nil
		}
		select {
		case e, ok := <-h.events:
			if !ok || e.Event == "exited" {
				return errors.New("the program ended before the save")
			}
		default:
		}
	}
	return fmt.Errorf("the program does not call main within %v", runLimit)
}

// end waits until hgo is done with a program that exited: it ends too, or waits
// for the next save if the program crashed.
func (h *hgoRun) end() error {
	late := time.After(runLimit)
	for {
		select {
		case e, ok := <-h.events:
			if !ok || e.Event == "waiting" {
				h.stop()
				return nil
			}
		case <-late:
			return errors.New("hgo does not end after the program")
		}
	}
}

// stop ends hgo and the program, if they still run.
func (h *hgoRun) stop() {
	if h.ended {
		return
	}
	if h.cmd.Process.Signal(os.Interrupt) != nil { // not on Windows
		h.cmd.Process.Kill()
	}
	late := time.AfterFunc(20*time.Second, func() {
		h.cmd.Process.Kill()
		if p, err := os.FindProcess(h.pid); h.pid != 0 && err == nil {
			p.Kill()
		}
	})
	defer late.Stop()
	for range h.events {
	}
	h.cmd.Wait()
	h.ended = true
}

// buffer can be read while a process writes to it.
type buffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

var _ io.Writer = (*buffer)(nil)

func (b *buffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *buffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// noise is what may differ between two starts of a program that does the same.
var noise = []struct {
	re *regexp.Regexp
	to string
}{
	{regexp.MustCompile(`hgo [·✗] (program (exited|crashed)|waiting for).*\n`), ""},
	{regexp.MustCompile(`\d{4}/\d\d/\d\d \d\d:\d\d:\d\d`), "TIME"}, // package log
	{regexp.MustCompile(` \+0x[0-9a-f]+\n`), "\n"},                 // where in a function
	{regexp.MustCompile(`0x[0-9a-f]+\??`), "0x_"},                  // addresses
	{regexp.MustCompile(`goroutine \d+`), "goroutine N"},           // the agent has some
	{regexp.MustCompile(`\b(gp|m|mp|p|sigcode|addr|pc)=\S+`), "$1=_"},
	{regexp.MustCompile(regexp.QuoteMeta(filepath.ToSlash(os.TempDir())) + `/[^ :]*/`), "TMP/"},
}

// clean returns what a program printed after its main function was called,
// without the noise and without the agent's goroutines in a traceback.
func clean(out string) string {
	if _, after, ok := strings.Cut(out, "@@START\n"); ok {
		out = after
	}
	for _, n := range noise {
		out = n.re.ReplaceAllString(out, n.to)
	}
	blocks := slices.DeleteFunc(strings.Split(out, "\n\n"), func(b string) bool {
		return strings.HasPrefix(b, "goroutine N ") && strings.Contains(b, "hotgraft/agent.")
	})
	return strings.TrimSpace(strings.Join(blocks, "\n\n"))
}

var blank = regexp.MustCompile(`\n{4,}`) // before the empty main

// compare is the report of a difference.
func (t *trial) compare(first string, got, want result) string {
	var b strings.Builder
	part := func(title, text string) {
		fmt.Fprintf(&b, "--- %s\n%s\n", title, strings.TrimRight(text, "\n"))
	}
	from := firstDifference(got.output, want.output)
	part(fmt.Sprintf("patched: exit code %d", got.code), excerpt(got.output, from))
	part(fmt.Sprintf("fresh start: exit code %d", want.code), excerpt(want.output, from))
	part("before the save", blank.ReplaceAllString(first, "\n"))
	part("saved, and in the fresh start", t.saved)
	return b.String()
}

// firstDifference returns the number of lines that are the same at the start.
func firstDifference(a, b string) int {
	x, y := strings.Split(a, "\n"), strings.Split(b, "\n")
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return n
}

// excerpt returns up to 60 lines of text, from a few before the given one.
func excerpt(text string, line int) string {
	lines := strings.Split(text, "\n")
	from := max(0, min(line, len(lines))-10)
	to := min(len(lines), from+60)
	out := strings.Join(lines[from:to], "\n")
	if from > 0 {
		out = fmt.Sprintf("[%d lines, the same in both]\n", from) + out
	}
	if to < len(lines) {
		out += fmt.Sprintf("\n[%d more lines]", len(lines)-to)
	}
	return out
}
