package main

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/goloader"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// testFlag is a flag of go test.
type testFlag struct {
	name    string
	boolean bool
	why     string // refused; "" for one that is passed on
	usage   string
}

const (
	noBench   = "hgo builds without inlining, so the times would say little; use go test"
	noProfile = "hgo builds without inlining, so a profile would say little; use go test"
	noFuzz    = "fuzzing goes on until it is stopped, and hgo waits for the end of a run; use go test"
)

// testFlags are the flags of go test that it doesn't share with go build. Those
// in GOFLAGS count too, as for go test.
var testFlags = []testFlag{
	{name: "run", usage: "run only the tests and examples whose names match this regular expression"},
	{name: "skip", usage: "leave out the tests and examples whose names match this regular expression"},
	{name: "v", boolean: true, usage: "print the names of the tests as they run, and what they log"},
	{name: "json", boolean: true, usage: "write the events of go test -json to standard output"},
	{name: "count", usage: "run each test this many times, for each save"},
	{name: "short", boolean: true, usage: "tell long tests to do less"},
	{name: "failfast", boolean: true, usage: "start no more tests in a run after one failed"},
	{name: "timeout", usage: `end a run, with the stacks of all goroutines, after this time (default "10m0s")`},
	{name: "parallel", usage: "how many tests that call t.Parallel run at the same time"},
	{name: "cpu", usage: "run the tests once for each of these values of GOMAXPROCS"},
	{name: "shuffle", usage: "run the tests in another order: on, off, or a seed"},
	{name: "fullpath", boolean: true, usage: "show full file names in error messages"},

	{name: "artifacts", boolean: true, why: "each run would fail to make the folder of the one before"},
	{name: "bench", why: noBench}, {name: "benchmem", boolean: true, why: noBench}, {name: "benchtime", why: noBench},
	{name: "blockprofile", why: noProfile}, {name: "blockprofilerate", why: noProfile}, {name: "cpuprofile", why: noProfile},
	{name: "memprofile", why: noProfile}, {name: "memprofilerate", why: noProfile}, {name: "mutexprofile", why: noProfile},
	{name: "mutexprofilefraction", why: noProfile}, {name: "trace", why: noProfile}, {name: "outputdir", why: "there are no profiles to write"},
	{name: "coverprofile", why: "patches would not be instrumented"},
	{name: "fuzz", why: noFuzz}, {name: "fuzztime", why: noFuzz}, {name: "fuzzminimizetime", why: noFuzz},
	{name: "c", boolean: true, why: "there would be nothing to run; use go test"},
	{name: "list", why: "there would be nothing to run; use go test"},
	{name: "vet", why: "hgo test does not run go vet"},
}

// testFlagValue is a flag of go test on hgo's command line.
type testFlagValue struct {
	values map[string]string
	flag   testFlag
}

func (v testFlagValue) String() string   { return "" }
func (v testFlagValue) IsBoolFlag() bool { return v.flag.boolean }
func (v testFlagValue) Set(s string) error {
	if v.flag.boolean {
		on, err := strconv.ParseBool(s)
		if err != nil {
			return errors.New("it must be true or false")
		}
		s = strconv.FormatBool(on)
	}
	v.values[v.flag.name] = s
	return nil
}

func testCmd(args []string) error {
	fs := flag.NewFlagSet("test", flag.ExitOnError)
	goBin := fs.String("go", "go", "go command used to build and patch")
	poll := fs.Duration("poll", 20*time.Millisecond, "how often to check files for changes")
	fresh := fs.Bool("fresh", false, "run go test itself for each save, with any of its flags and packages: slower, but nothing that an earlier run or the setup left behind can change a result")
	flags := newBuildFlags(fs)
	flags.structFieldsFlag(fs)
	flags.liveEmbedsFlag(fs)
	fs.BoolVar(&flags.debug, "debug", false, "turn off optimizations, for debuggers; -gcflags='all=-N -l' is the same")
	line := map[string]string{}
	for _, f := range testFlags {
		fs.Var(testFlagValue{line, f}, f.name, f.usage)
	}
	fs.Usage = func() {
		flagUsage(fs, "hgo test [flags] [PKG] [flags] [-args ARGS...]", strings.Replace(buildFlagUsage, " -overlay,", "", 1))
	}
	// As with go test, flags can come after the package too, and what follows
	// -args is for the tests.
	var pkgs, rest []string
	if i := slices.IndexFunc(args, func(a string) bool { return a == "-args" || a == "--args" }); i >= 0 {
		args, rest = args[:i], args[i+1:]
	}
	for len(args) > 0 {
		_ = fs.Parse(args)
		if args = fs.Args(); len(args) > 0 {
			pkgs, args = append(pkgs, args[0]), args[1:]
		}
	}
	if *poll <= 0 {
		return fmt.Errorf("-poll must be positive, not %v", *poll)
	}
	if *fresh {
		asked := false // it is on by default
		fs.Visit(func(f *flag.Flag) { asked = asked || f.Name == "struct-fields" })
		if asked && flags.structs {
			return errors.New("-struct-fields is for patches, and -fresh makes none")
		}
		return newFreshTests(*goBin, flags, line, pkgs, rest, *poll).run()
	}
	if len(pkgs) > 1 {
		return fmt.Errorf("hgo test takes one package, not %d (%s); with -fresh it takes any", len(pkgs), strings.Join(pkgs, " "))
	}
	if _, err := proto.SocketDir(); err != nil {
		return err // the agent would refuse it too
	}
	proto.Sweep()

	t := &testRun{goBin: *goBin, stream: len(pkgs) == 0, noted: map[string]bool{}}
	flags.other, flags.debugGiven = map[string]string{}, given(fs, "debug")
	if err := flags.read(*goBin); err != nil {
		return err
	}
	if err := t.setFlags(flags.other, line); err != nil {
		return err
	}
	if flags.values["overlay"] != "" {
		return errors.New("-overlay is not supported by hgo test: it needs an overlay of its own")
	}
	opts := flags.devOptions()
	dir, err := packageDir(*goBin, append(pkgs, ".")[0], opts.flags())
	if err != nil {
		return err
	}
	cache, err := build.CacheDir()
	if err != nil {
		return err
	}
	if t.goBin, t.goroot, err = overlayGo(*goBin, dir, cache); err != nil {
		return err
	}
	h := sha256.Sum256([]byte(strings.Join(append(opts.flags(), dir), "\x00")))
	if t.pkg, err = findTestPackage(t.goBin, dir, filepath.Join(cache, "test-"+hex.EncodeToString(h[:8])), opts.flags()); err != nil {
		return err
	}
	if _, err := t.pkg.generate(); errors.Is(err, errNoTests) {
		return fmt.Errorf("%w in %s", err, relDir(dir))
	} else if err != nil {
		return err
	}
	t.pkg.look.changed(t.pkg.dir, t.pkg.name == "main")
	t.args = append(t.args, rest...)

	tmp, err := os.MkdirTemp("", "hotgraft-")
	if err != nil {
		return err
	}
	if flags.on("work") {
		fmt.Fprintf(os.Stderr, "WORK=%s\n", tmp)
	} else {
		defer removeTemp(tmp)
	}
	bin, err := flags.output(tmp, t.pkg.mainDir)
	if err != nil {
		return err
	}
	if flags.values["o"] == "" { // as go test names it
		bin = filepath.Join(tmp, "bin", filepath.Base(t.pkg.path)+".test"+exeSuffix())
	}
	flags.test = true
	r := &runner{goBin: t.goBin, dir: t.pkg.mainDir, args: t.args, flags: flags, poll: *poll, tmp: tmp, bin: bin, sigs: make(chan os.Signal, 2), tests: t}
	r.embeds.of = map[string]string{t.pkg.extDir: t.pkg.dir}
	signal.Notify(r.sigs, os.Interrupt, syscall.SIGTERM)
	if !signal.Ignored(syscall.SIGHUP) { // it is under nohup
		signal.Notify(r.sigs, syscall.SIGHUP) // the terminal was closed
	}
	r.control = newControl(t.pkg.dir)
	defer r.control.close()
	t.result = 1 // until a run says otherwise
	if err := r.start(); err != nil {
		var in interrupted
		var be *buildError
		var ce *build.CompileError
		var code exitCode
		switch {
		case errors.As(err, &in):
			return exitCode(1) // as go test
		case errors.As(err, &be), errors.As(err, &ce), errors.As(err, &code):
			r.failed(err) // unlike a program, a test is often written before its code
		default:
			return err
		}
	}
	return r.loop()
}

// testRun runs the tests of a package, again after each save that is live.
type testRun struct {
	goBin        string
	goroot       string // of go test
	pkg          *testPackage
	args         []string // for the test binary
	stream       bool     // print what the tests print at once: no package was given, as with go test
	verbose      bool
	json         bool
	timeout      time.Duration
	out          *testOutput     // of the program that runs
	started      time.Time       // the program, until its first run is over
	live         bool            // there is code that the tests did not run with yet
	result       int             // the exit code of the last run
	moved        map[string]bool // functions that a patch has only for their lines
	may          []string        // those in it that may have run before the tests
	runs         int             // of the program
	left         []string        // variables that these runs changed
	vars         map[string]int64
	noted        map[string]bool // what the user was told about already, by symbol
	graph        map[string]map[string]diff.Refs
	graphOf      map[string]string
	interrupting bool
	lookErr      error // the last from looking for changes
}

// setFlags takes the flags of go test in GOFLAGS, which those on the command
// line override.
func (t *testRun) setFlags(goflags, line map[string]string) error {
	t.timeout = 10 * time.Minute
	t.args = []string{"-test.paniconexit0"}
	for _, f := range testFlags {
		v, ok := line[f.name]
		where := ""
		if !ok {
			if v, ok = goflags[f.name]; !ok {
				continue
			}
			where = "GOFLAGS: "
			if err := (testFlagValue{map[string]string{}, f}).Set(v); err != nil {
				return fmt.Errorf("GOFLAGS: invalid value %q for flag -%s: %w", v, f.name, err)
			}
		}
		if f.why != "" {
			if v == "false" && f.boolean || f.name == "vet" && v == "off" {
				continue
			}
			return fmt.Errorf("%s-%s is not supported: %s", where, f.name, f.why)
		}
		switch f.name {
		case "json":
			t.json = v == "true"
			continue
		case "v":
			t.verbose = v == "true"
			continue
		case "timeout":
			d, err := time.ParseDuration(v)
			if err != nil {
				return fmt.Errorf("%sinvalid value %q for flag -timeout: %w", where, v, err)
			}
			t.timeout = d
			continue
		}
		t.args = append(t.args, "-test."+f.name+"="+v)
	}
	t.args = append(t.args, "-test.timeout="+t.timeout.String())
	switch {
	case t.json:
		t.args = append(t.args, "-test.v=test2json")
	case t.verbose:
		t.args = append(t.args, "-test.v=true")
	}
	return nil
}

// attach prepares the start of the program: it runs in the folder of the
// package, without input, and hgo reads what it prints.
func (t *testRun) attach(cmd *exec.Cmd) {
	t.started, t.runs, t.left, t.may = time.Now(), 0, nil, nil
	t.out = newTestOutput(t.json)
	t.graph, t.graphOf = map[string]map[string]diff.Refs{}, map[string]string{}
	cmd.Dir = t.pkg.dir
	// As go test does: a test that runs go gets the one that built it.
	path := filepath.Join(t.goroot, "bin")
	if p := os.Getenv("PATH"); p != "" {
		path += string(os.PathListSeparator) + p
	}
	cmd.Env = append(cmd.Env, "PATH="+path, "PWD="+t.pkg.dir, proto.TestEnv+"="+string(t.out.mark))
	if t.goBin != "" && t.goroot != t.pkg.ctx.GOROOT {
		cmd.Env = append(cmd.Env, "GOROOT="+t.goroot) // for runtime.GOROOT, which would name the link
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, t.out, t.out
	shield(cmd)                     // hgo sees to it that TestMain can clean up on Ctrl-C
	cmd.WaitDelay = 2 * time.Second // for what a test left behind that has the output open
}

// testOutput takes what a test binary prints, and finds the end of each run in
// it.
type testOutput struct {
	mark []byte // what ends a run
	json bool

	mu   sync.Mutex
	to   io.Writer     // of the run under way; nil between runs
	held []byte        // may be the beginning of a mark
	done chan struct{} // gets one for each mark
}

func newTestOutput(json bool) *testOutput {
	return &testOutput{mark: []byte("\x01hgo test " + rand.Text() + "\x01"), json: json, done: make(chan struct{}, 1)}
}

func (o *testOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	data := append(o.held, p...)
	for {
		i := bytes.Index(data, o.mark)
		if i < 0 {
			break
		}
		o.emit(data[:i])
		data = data[i+len(o.mark):]
		o.to = nil
		select {
		case o.done <- struct{}{}:
		default:
		}
	}
	keep := min(len(data), len(o.mark)-1)
	for !bytes.HasPrefix(o.mark, data[len(data)-keep:]) {
		keep--
	}
	o.emit(data[:len(data)-keep])
	o.held = slices.Clone(data[len(data)-keep:])
	return len(p), nil
}

func (o *testOutput) emit(p []byte) {
	if len(p) == 0 {
		return
	}
	switch {
	case o.to != nil:
		_, _ = o.to.Write(p)
	case o.json:
		_, _ = os.Stderr.Write(p)
	default: // before the tests, or after: TestMain cleaning up
		_, _ = os.Stdout.Write(p)
	}
}

// begin sends what follows to w.
func (o *testOutput) begin(w io.Writer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.to = w
}

// end does it no longer.
func (o *testOutput) end() {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.held) > 0 {
		o.emit(o.held)
		o.held = nil
	}
	o.to = nil
}

// tail is a writer that remembers how the output ends.
type tail struct {
	n    int
	last byte
}

func (t *tail) Write(p []byte) (int, error) {
	if len(p) > 0 {
		t.n, t.last = t.n+len(p), p[len(p)-1]
	}
	return len(p), nil
}

// newReport returns where the result of a run goes: to standard output, with
// -json through go tool test2json. done has to be called at the end.
func (t *testRun) newReport() (w io.Writer, done func()) {
	if !t.json {
		return os.Stdout, func() {}
	}
	c := exec.Command(t.goBin, "tool", "test2json", "-t", "-p", t.pkg.path)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	shield(c) // it has to outlive the run
	in, err := c.StdinPipe()
	if err == nil {
		err = c.Start()
	}
	if err != nil {
		warn("test2json: %v", err)
		return os.Stdout, func() {}
	}
	return in, func() {
		in.Close()
		_ = c.Wait()
	}
}

// patience is how long a run may go on after a save. Its result is outdated by
// then, and it may be the save that ends an endless loop.
const patience = 5 * time.Second

// run runs the tests once, and prints the result as go test does. If the
// program ended, or a signal ended hgo, r.app is nil or stop is true.
func (t *testRun) run(r *runner) (stop bool, err error) {
	t.live = false
	app := r.app
	vars, err := t.variables(r)
	if err != nil {
		warn("%v", err)
	}
	t.note(t.may, "%s may have run before the tests, and what it did then stays")
	t.note(t.left, "this run starts with what earlier ones left in %s")
	t.may = nil
	t.runs++
	t0 := t.started
	if t0.IsZero() {
		t0 = time.Now()
	}
	t.started = time.Time{}
	report, done := t.newReport()
	defer done()
	var end tail
	var held bytes.Buffer
	switch {
	case t.stream && !t.json:
		t.out.begin(io.MultiWriter(report, &end))
	case t.json || t.verbose:
		t.out.begin(io.MultiWriter(report, &held, &end))
	default:
		t.out.begin(io.MultiWriter(&held, &end))
	}
	buffered := !t.stream && !t.json && !t.verbose

	over := make(chan *proto.Response, 1)
	go func() {
		// Without a limit: the test binary has one.
		if resp, err := ask(app.cmd.Process.Pid, proto.Request{Test: proto.TestRun, Vars: vars}, 0, nil, nil); err == nil && resp.OK {
			over <- resp
		}
	}()
	var late <-chan time.Time
	if t.timeout > 0 {
		late = time.After(t.timeout + time.Minute) // as go test
	}
	code, killed := 0, ""
	var saved time.Time // during the run
	for waiting := true; waiting; {
		select {
		case resp := <-over:
			waiting = false
			code, t.left = resp.Code, resp.Changed
			select {
			case <-t.out.done:
			case <-time.After(2 * time.Second): // a test closed the output
				t.out.end()
			}
		case <-app.done:
			waiting = false
			t.out.end()
			app.cleanup()
			r.app = nil
			if app.err != nil && !errors.Is(app.err, exec.ErrWaitDelay) {
				code = 1
				if killed != "" {
					fmt.Fprintf(cmpWriter(buffered, &held, report), "*** Test killed: ran too long (%s).\n", killed)
				}
			}
		case sig := <-r.sigs:
			t.result = 1
			t.interrupting = true
			err := r.stop(sig)
			t.out.end()
			if buffered {
				_, _ = os.Stdout.Write(held.Bytes())
			}
			return true, err
		case <-late:
			killed = (t.timeout + time.Minute).String()
			_ = app.cmd.Process.Kill()
		case <-time.After(r.watch.interval(r.poll)):
			switch {
			case !saved.IsZero():
			case !maps.Equal(r.look(), r.seen):
				saved = time.Now()
				continue
			default:
				continue
			}
			if time.Since(saved) < patience || debugged(app.cmd.Process.Pid) {
				continue
			}
			restarting("ending the tests, which still run the code from before the save (state is lost)")
			app.end = nil // they are not at the end of m.Run
			app.stop()
			t.out.end()
			r.app, t.result = nil, 1
			return false, nil
		}
	}

	took := fmt.Sprintf("%.3fs", time.Since(t0).Seconds())
	seen := !t.stream && end.n > 0 // go test looks only at what it keeps
	if code == 0 {
		t.result = 0
		note := ""
		if none := []byte("testing: warning: no tests to run\n"); bytes.HasPrefix(held.Bytes(), none) || bytes.Contains(held.Bytes(), append([]byte("\n"), none...)) {
			note = " [no tests to run]"
		}
		if !buffered && seen && end.last != '\n' {
			fmt.Fprintln(report)
		}
		fmt.Fprintf(report, "ok  \t%s\t%s%s\n", t.pkg.path, took, note)
	} else {
		t.result = 1
		if buffered {
			_, _ = report.Write(held.Bytes())
		}
		status := fmt.Sprintf("exit status %d", code)
		if r.app == nil {
			status = app.err.Error()
		}
		var ee *exec.ExitError
		if signaled := r.app == nil && (!errors.As(app.err, &ee) || !ee.Exited()); signaled || !seen {
			fmt.Fprintln(report, status)
		} else if end.last != '\n' {
			fmt.Fprintln(report)
		}
		prefix := ""
		if t.json {
			prefix = "\x16"
		}
		fmt.Fprintf(report, "%sFAIL\t%s\t%s\n", prefix, t.pkg.path, took)
		if !t.json && !t.stream {
			fmt.Fprintln(report, "FAIL")
		}
	}
	if r.app == nil {
		idle("the test program ended, waiting for the next save")
	}
	return false, nil
}

func cmpWriter(buffered bool, a, b io.Writer) io.Writer {
	if buffered {
		return a
	}
	return b
}

// unbuilt reports that there is nothing to run, as go test does: the build
// failed, or the program ended while it initialized its packages.
func (t *testRun) unbuilt(err error) {
	report, done := t.newReport()
	defer done()
	t.result, t.live = 1, false
	var code exitCode
	if errors.As(err, &code) {
		fmt.Fprintf(report, "FAIL\t%s\t%.3fs\n", t.pkg.path, time.Since(t.started).Seconds())
		return
	}
	fmt.Fprintf(report, "FAIL\t%s [build failed]\n", t.pkg.path)
}

// exited handles the end of the program between two runs: something that a
// test started, or TestMain, ended it.
func (t *testRun) exited(r *runner) {
	r.app.cleanup()
	t.out.end()
	fail("the test program ended after the run: %v", cmp.Or(r.app.exitError(), error(exitCode(0))))
	t.result = 1
	r.app = nil
}

// testGrace is how long TestMain has to clean up after the tests.
const testGrace = 30 * time.Second

// end lets TestMain go on after its call of m.Run, and waits for the program to
// exit. It returns false if that takes too long, or a signal came.
func (t *testRun) end(app *process, sigs <-chan os.Signal) (bool, os.Signal) {
	if _, err := ask(app.cmd.Process.Pid, proto.Request{Test: proto.TestEnd}, 5*time.Second, nil, nil); err != nil {
		select {
		case <-app.done:
		case <-time.After(time.Second):
			return false, nil
		}
	}
	slow := time.After(2 * time.Second)
	for limit := time.After(testGrace); ; {
		select {
		case <-app.done:
			t.out.end()
			return true, nil
		case <-slow:
			step("waiting for the end of TestMain")
		case sig := <-sigs:
			return false, sig
		case <-limit:
			warn("TestMain did not end in %v after the tests", testGrace)
			return false, nil
		}
	}
}

// endForRestart is end when another program follows. A signal is left for
// what comes next to see.
func (t *testRun) endForRestart(r *runner, app *process) bool {
	ok, sig := t.end(app, r.sigs)
	if sig != nil {
		select {
		case r.sigs <- sig:
		default:
		}
	}
	return ok
}

// stop ends the program and hgo, with the result of the last run.
func (t *testRun) stop(r *runner, sig os.Signal) error {
	app := r.app
	switch {
	case app == nil:
	case t.interrupting:
		// During a run it ends as under go test: at once.
		signalGroup(app.cmd.Process, sig)
		select {
		case <-app.done:
			app.cleanup()
		case <-r.sigs:
			signalGroup(app.cmd.Process, os.Kill)
			app.kill()
		case <-time.After(5 * time.Second):
			warn("the tests did not end, killing them")
			signalGroup(app.cmd.Process, os.Kill)
			app.kill()
		}
	default:
		if ok, _ := t.end(app, r.sigs); !ok {
			app.kill()
			t.result = 1
		}
		app.cleanup()
		if app.err != nil && !errors.Is(app.err, exec.ErrWaitDelay) {
			t.result = 1
		}
	}
	if t.result == 0 {
		return nil
	}
	return exitCode(t.result)
}

// checkAnew forgets what check found: a patch can be compiled more than once.
func (t *testRun) checkAnew() {
	if t != nil {
		t.moved, t.may = map[string]bool{}, nil
	}
}

// check looks at a change of a package that is about to be patched. Code that
// ran before the tests, and does not run again, cannot be patched: what it
// made is there as the old code made it. And a function that only moved to
// other lines is patched as well if it is in a test file, or a failure would
// name the wrong line.
func (t *testRun) check(r *runner, c *compiled, d *diff.Result) error {
	if t == nil {
		return nil
	}
	once, maybe, err := t.once(r)
	if err != nil {
		return err
	}
	var why []string
	for _, f := range d.Changed {
		delete(t.moved, f)
		if maybe[f] != "" {
			t.may = append(t.may, f)
		}
		by, ok := once[f]
		switch {
		case !ok:
		case f == "main.main":
			why = append(why, "TestMain is new, or gone")
		case by == "" || by == "main.main":
			why = append(why, "runs only once: "+shortName(f))
		default:
			why = append(why, "runs only once: "+shortName(f)+", for "+shortName(by))
		}
	}
	if len(why) > 0 {
		return needsRestart(why...)
	}
	if c.s.added {
		return nil
	}
	moved, err := diff.Moved(c.s.base, c.res.Object, c.res.PkgPath, "_test.go")
	if err != nil {
		return err
	}
	for _, f := range moved {
		if _, renamed := d.Closures[f]; !renamed && !slices.Contains(d.Changed, f) {
			d.Changed = append(d.Changed, f)
			t.moved[f] = true
		}
	}
	slices.Sort(d.Changed)
	return nil
}

// note tells once about something that can make a result differ from that of a
// new process.
func (t *testRun) note(syms []string, format string) {
	syms = slices.DeleteFunc(slices.Clone(syms), func(s string) bool { return t.noted[s] })
	if len(syms) == 0 {
		return
	}
	for _, s := range syms {
		t.noted[s] = true
	}
	idle(format+"; hgo test -fresh has a new process for each run", names(syms))
}

// variables returns the package-level variables of the program's own packages,
// as it was built.
func (t *testRun) variables(r *runner) (map[string]int64, error) {
	if t.runs > 0 {
		return t.vars, nil
	}
	t.vars = map[string]int64{}
	for _, s := range r.sessions {
		if s.added || s.cgo || s.importPath == "" {
			continue
		}
		vars, err := diff.Vars(s.base, s.pkgPath)
		if err != nil {
			return nil, err
		}
		maps.Copy(t.vars, vars)
	}
	return t.vars, nil
}

// setup returns the functions that run once, for checkValues. main leads to the
// tests too, so it is not among them, but what it calls is. others are those
// that do so for another reason than the initialization of a package, for
// initsOf: that looks at each part of the initialization.
func (t *testRun) setup(r *runner) (all, others []string, err error) {
	if t == nil {
		return nil, nil, nil
	}
	once, _, err := t.once(r)
	if err != nil {
		return nil, nil, err
	}
	refs := map[string]diff.Refs{}
	for d := range r.sessions {
		maps.Copy(refs, t.graph[d])
	}
	delete(refs, "main.hgoLists") // as in once
	rest, _ := diff.Once(refs, nil)
	delete(once, "main.main")
	delete(rest, "main.main")
	return slices.Sorted(maps.Keys(once)), slices.Sorted(maps.Keys(rest)), nil
}

// once returns the functions of the running program that ran before the tests,
// or run only once, and those that may have.
func (t *testRun) once(r *runner) (once, maybe map[string]string, err error) {
	all := map[string]diff.Refs{}
	var prefixes []string
	for d, s := range r.sessions {
		if s.added || s.cgo || s.importPath == "" {
			continue
		}
		fi, err := os.Stat(s.base)
		if err != nil {
			return nil, nil, err
		}
		state := fmt.Sprint(fi.Size(), fi.ModTime().UnixNano())
		if t.graphOf[d] != state {
			if t.graph[d], err = diff.Calls(s.base, s.pkgPath); err != nil {
				return nil, nil, err
			}
			t.graphOf[d] = state
		}
		maps.Copy(all, t.graph[d])
		prefixes = append(prefixes, goloader.PathToPrefix(s.pkgPath))
	}
	delete(all, "main.hgoLists") // main has it for the runs
	once, maybe = diff.Once(all, prefixes)
	return once, maybe, nil
}

// edited leaves out the functions that were patched only because they moved.
func (t *testRun) edited(funcs []string) []string {
	if t == nil {
		return funcs
	}
	funcs = slices.DeleteFunc(funcs, func(f string) bool { return t.moved[f] })
	if i := slices.Index(funcs, "main.hgoLists"); i >= 0 {
		funcs[i] = "the list of tests"
	}
	return funcs
}
