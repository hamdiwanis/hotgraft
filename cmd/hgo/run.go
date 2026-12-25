package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// devFlags are required for patching: no inlining, runtime linknames, and the
// symbol table (-s=false, after the user's -ldflags, wins over their -s). With
// debug, optimizations are off too, and the debug information is kept.
func devFlags(ldflags string, debug bool) []string {
	ld := "-ldflags=-checklinkname=0"
	if ldflags != "" {
		ld += " " + ldflags
	}
	ld += " -s=false"
	if debug {
		ld += " -w=false"
	}
	return []string{"-gcflags=all=" + gcflags(debug), ld}
}

func gcflags(debug bool) string {
	if debug {
		return "-N " + build.DevGCFlags
	}
	return build.DevGCFlags
}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	goBin := fs.String("go", "go", "go command used to build and patch")
	poll := fs.Duration("poll", 20*time.Millisecond, "how often to check files for changes")
	tags := fs.String("tags", "", "build tags, as for go build")
	ldflags := fs.String("ldflags", "", "linker flags, as for go build (e.g. -X main.version=dev)")
	debug := fs.Bool("debug", false, "turn off optimizations, for debuggers: slower, but every variable can be inspected")
	onPatch := fs.String("on-patch", "", "shell command to run after each save that is live, patched or with a restart")
	jsonOut := fs.Bool("json", false, "write events to standard output, one JSON object per line; the program's standard output goes to standard error")
	race := fs.Bool("race", false, "not supported: race-instrumented code cannot be patched")
	fs.BoolVar(&verbose, "v", verbose, "print timings, loaded packages and code pool use")
	_ = fs.Parse(args)
	sigs := make(chan os.Signal, 2)
	if *jsonOut {
		// Whoever reads the events is gone, an editor that crashed for one:
		// end the session as if the terminal was closed. SIGPIPE would end
		// hgo alone and leave the program running.
		signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
		gone := sync.OnceFunc(func() { // a second signal would kill the program
			select {
			case sigs <- syscall.SIGHUP:
			default: // hgo is about to stop anyway
			}
		})
		events = &eventLog{w: os.Stdout, gone: gone}
		go func() { // there may be no event for hours
			if waitReaderGone(uintptr(syscall.Stdout)) {
				gone()
			}
		}()
	}
	if *race {
		return errors.New("-race is not supported: patches would not be race-instrumented; use go run -race for race testing")
	}
	if *poll <= 0 {
		return fmt.Errorf("-poll must be positive, not %v", *poll)
	}
	if fs.NArg() < 1 {
		usage()
	}
	if os.Getenv("HOTGRAFT") == "off" {
		return errors.New("HOTGRAFT=off disables the agent: unset it to use hgo run")
	}
	if _, err := proto.SocketDir(); err != nil {
		return err // the agent would refuse it too
	}
	proto.Sweep()
	dir, err := packageDir(*goBin, fs.Arg(0), *tags)
	if err != nil {
		return err
	}
	if err := checkGoflags(*goBin, dir); err != nil {
		return err
	}
	for _, f := range strings.Fields(*ldflags) {
		if f == "-s" || f == "-s=true" {
			warn("-s is ignored: patching needs the symbol table")
		}
	}

	tmp, err := os.MkdirTemp("", "hotgraft-")
	if err != nil {
		return err
	}
	defer removeTemp(tmp)
	r := &runner{goBin: *goBin, dir: dir, args: fs.Args()[1:], opts: devOptions{Tags: *tags}, ldflags: *ldflags, debug: *debug,
		tmp: tmp, bin: filepath.Join(tmp, "bin", filepath.Base(dir)+exeSuffix()), sigs: sigs}
	// Catch signals before starting the program: a program started while
	// hgo still ignores SIGINT (as a background job of a script does) would
	// inherit that and ignore Ctrl-C too.
	signal.Notify(r.sigs, os.Interrupt, syscall.SIGTERM)
	if !signal.Ignored(syscall.SIGHUP) { // it is under nohup
		signal.Notify(r.sigs, syscall.SIGHUP) // the terminal was closed
	}
	if err := r.start(); err != nil {
		var in interrupted
		if errors.As(err, &in) {
			return in.exitCode()
		}
		return err
	}
	if *onPatch != "" {
		r.hook = newHook(*onPatch) // only now: the first start is not a save
		defer r.hook.stop()
	}

	for {
		var exited <-chan struct{}
		if r.app != nil {
			exited = r.app.done
		}
		select {
		case <-exited:
			r.app.cleanup()
			if r.app.err != nil {
				fail("program exited: %v", r.app.err)
			} else {
				idle("program exited")
			}
			return r.app.exited()
		case sig := <-r.sigs:
			return r.stop(sig)
		case err := <-r.hook.finishes():
			r.hook.finished(err)
			continue
		case <-time.After(r.watch.interval(*poll)):
		}
		if r.app != nil && r.app.replaced() {
			r.restartNow("the program replaced itself (exec) and runs without the earlier patches")
			continue
		}
		cur := r.watch.snapshot(r.dirs)
		if !r.lookAtEmbeds(*poll) && maps.Equal(cur, r.seen) {
			continue
		}
		// Wait until the files stop changing: an editor (or a script) that
		// truncates and then writes would otherwise be seen mid-save.
		for {
			time.Sleep(r.embeds.settle(*poll))
			next := r.watch.snapshot(r.dirs)
			if !(r.lookAtEmbeds(*poll) && r.embeds.refresh()) && maps.Equal(next, cur) {
				break
			}
			cur = next
		}
		var changed []string
		for _, d := range r.dirs {
			if cur[d] != r.seen[d] {
				changed = append(changed, d)
			}
		}
		// What is compiled next is at least as new as this. A save made
		// meanwhile differs from it, so the next look finds it.
		r.seen = cur
		if r.app == nil {
			// The last build failed: try again with this save.
			if err := r.start(); err != nil {
				r.failed(err)
			}
			continue
		}
		moved, same := r.embeds.compare()
		changed = append(changed, moved...)
		if len(changed) > 0 || len(r.embeds.why) > 0 || len(r.pending) > 0 {
			r.patch(changed)
		} else if same {
			idle("saved, no embedded file changed")
			emit("unchanged", noDetails{})
		}
	}
}

const agentPkg = hotgraftModule + "/agent"

// packageDir resolves hgo run's package argument (a directory, or an import
// path or pattern go list knows) to the main package's directory.
func packageDir(goBin, arg, tags string) (string, error) {
	if fi, err := os.Stat(arg); err == nil && fi.IsDir() {
		return filepath.Abs(arg)
	}
	if strings.HasSuffix(arg, ".go") {
		return "", fmt.Errorf("hgo run takes a package (a directory or import path), not files: try hgo run %s", filepath.Dir(arg))
	}
	args := []string{"list"}
	if tags != "" {
		args = append(args, "-tags="+tags)
	}
	out, err := goOutput(goBin, ".", nil, append(args, "-f", "{{.Dir}}", arg)...)
	if err != nil {
		return "", fmt.Errorf("%s is not a directory, and %w", arg, err)
	}
	if dirs := strings.Fields(out); len(dirs) == 1 {
		return dirs[0], nil
	}
	return "", fmt.Errorf("%s names more than one package", arg)
}

// patch patches the packages in dirs, recompiling the packages that import
// one whose API changed, or restarts the program if a change cannot be
// patched. So does a change of an embedded file. Nothing is patched, and the
// program keeps running, unless every package compiles; packages that did not
// compile are tried again with the next save.
func (r *runner) patch(dirs []string) {
	t0 := time.Now()
	for _, d := range dirs {
		r.pending[d] = true
	}
	out, err := os.MkdirTemp(r.tmp, "patch-")
	if err != nil {
		failed(err)
		return
	}
	var all []*compiled
	defer func() {
		// By now the patch is live. The report about its closures may still
		// be under way, and needs the files.
		for _, c := range all {
			c.res.Captures()
		}
		os.RemoveAll(out)
	}()

	// Compile dependencies first, against the code now running: the archives
	// go list reported may predate the program's own packages' last changes.
	overrides := map[string]string{}
	for _, s := range r.sessions {
		if !s.cgo && s.importPath != "" {
			overrides[s.importPath] = s.base
		}
	}
	if !r.discover(t0) {
		return
	}
	r.embeds.resolve(r.builder)
	todo := maps.Clone(r.pending)
	stale := map[string]bool{} // imports, directly or not, a package whose API changed
	for _, d := range r.order() {
		if !todo[d] {
			continue
		}
		s := r.sessions[d]
		if s.cgo && len(r.embeds.why) > 0 {
			continue // restarts for that
		}
		if s.cgo {
			r.restartNow(path.Base(s.importPath) + " uses cgo, which cannot be patched")
			return
		}
		c, err := s.compile(out, overrides, true)
		if errors.Is(err, build.ErrCgo) {
			r.restartNow(path.Base(s.importPath) + " uses cgo, which cannot be patched")
			return
		}
		if err != nil {
			failed(err)
			return // keep r.pending: try again with the next save
		}
		overrides[c.res.ImportPath] = c.res.Object
		if c.api != s.api || stale[d] {
			// Importers compiled the old constants, types or generic code,
			// and theirs did through them.
			for _, dd := range r.importers(s.importPath) {
				todo[dd], stale[dd] = true, true
			}
		}
		all = append(all, c)
	}
	if len(r.embeds.why) > 0 {
		r.restartNow()
		return
	}

	changes := make([]*diff.Result, len(all))
	renamed := map[string]bool{}
	for i, c := range all {
		d, err := c.s.check(c)
		if errors.Is(err, errNeedsRestart) {
			r.restartNow(reasons(err)...)
			return
		}
		if err != nil {
			failed(err)
			return
		}
		// Every package that uses an instance of a generic function has a
		// copy of it, but its closures get their new names once.
		maps.DeleteFunc(d.Closures, func(old, _ string) bool {
			again := renamed[old]
			renamed[old] = true
			return again
		})
		changes[i] = d
	}
	for _, d := range changes {
		r.methods.add(d.Methods)
	}
	if err := r.methods.check(known{pid: r.app.cmd.Process.Pid, instance: r.app.instance, archives: r.builder.Archives(), own: overrides, linked: r.builder.Linked, all: true, interrupts: r.sigs}); err != nil {
		r.refused(err)
		return
	}
	if err := r.checkBreakpoints(all, changes); err != nil {
		r.refused(err)
		return
	}
	var patched, old []string
	last := -1 // of the packages to patch
	for i, d := range changes {
		if len(d.Changed) > 0 || len(d.Closures) > 0 || len(all[i].init) > 0 {
			last = i
		}
	}
	for i, c := range all {
		d := changes[i]
		if len(d.Changed) == 0 && len(d.Closures) == 0 && len(c.init) == 0 {
			if err := c.s.accept(c, d); err != nil {
				failed(err)
				return
			}
			continue
		}
		var save []string
		if i == last {
			// Now all of the save is live.
			save = fullNames(slices.Concat(patched, c.names(d)))
		}
		funcs, err := c.s.apply(c, d, save)
		if err != nil {
			r.refused(err)
			return
		}
		patched, old = append(patched, funcs...), append(old, d.Kept...)
	}
	// An instance of a generic function is in every package using it.
	patched, old = sortedOnce(patched), sortedOnce(old)
	clear(r.pending)
	for _, c := range all {
		r.embeds.patched(c.s.dir, r.builder.Embeds(c.s.dir), t0)
	}
	if len(patched) == 0 {
		idle("saved, no function bodies changed")
		emit("unchanged", noDetails{})
		return
	}
	took := time.Since(t0)
	done("patched %s · %s", names(patched), ms(took))
	kept(old)
	emit("patched", patchedEvent{fullNames(patched), float64(took.Microseconds()) / 1000, fullNames(old)})
	r.hook.live(change{pid: r.app.cmd.Process.Pid, funcs: patched})
}

// sortedOnce returns the strings sorted, each once.
func sortedOnce(list []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(list)))
}

// refused deals with a patch that the agent did not apply because of err. It
// restarts the program, unless a debugger's breakpoint is in the way, or a
// signal for hgo came meanwhile. Then the changes stay in r.pending.
func (r *runner) refused(err error) {
	var bp *breakpointError
	var in interrupted
	switch {
	case errors.As(err, &bp):
		failed(fmt.Errorf("%w\nclear it and save again", err))
	case errors.As(err, &in):
		r.sigs <- in.sig // the main loop ends hgo
	default:
		why := reasons(err)
		if why == nil {
			why = []string{err.Error()}
		}
		// Earlier packages of this save may be patched already: a fresh
		// start is the only consistent state.
		r.restartNow(why...)
	}
}

// checkBreakpoints returns an error if a debugger is in the way of any of the
// changes, so that a save of several packages is patched whole or not at all.
// The agent makes sure of that for one.
func (r *runner) checkBreakpoints(all []*compiled, changes []*diff.Result) error {
	var reqs []proto.Request
	for i, c := range all {
		if len(changes[i].Changed) > 0 {
			req := request(c, changes[i])
			req.Check = true
			reqs = append(reqs, req)
		}
	}
	if len(reqs) < 2 {
		return nil
	}
	set := &breakpointError{}
	for _, req := range reqs {
		var bp *breakpointError
		if _, err := all[0].s.send(req, ""); errors.As(err, &bp) {
			set.funcs = append(set.funcs, bp.funcs...)
		} else if err != nil {
			return err
		}
	}
	if len(set.funcs) == 0 {
		return nil
	}
	slices.Sort(set.funcs)
	set.funcs = slices.Compact(set.funcs)
	return set
}

// discover finds the packages of the program's own that the pending ones
// import for the first time, and starts to watch them. The code in them is
// new to the program: it is loaded when a patch uses it. discover returns
// false if there is nothing to patch now. t0 is when patching began.
func (r *runner) discover(t0 time.Time) bool {
	look := func(added bool) bool {
		for _, d := range slices.Sorted(maps.Keys(r.pending)) {
			if r.sessions[d].added != added {
				continue
			}
			own, err := r.builder.Own(d)
			if err != nil {
				var deps *build.DepsChanged
				switch {
				case errors.As(err, &deps):
					r.restartNow("dependency changed: " + strings.Join(deps.Packages, ", "))
				case r.dev.changed():
					// go get, for one: the program's build knows nothing of it.
					r.restartNow("go.mod changed")
				default:
					// The mistake can be in a new one. Its files may have
					// been saved again since the compiler read them.
					own, patterns := r.imported(d)
					r.add(own)
					r.embeds.expect(patterns, t0)
					for dd := range own {
						if savedSince(dd, t0) {
							r.seen[dd] = ""
						}
					}
					failed(err)
				}
				return false
			}
			r.add(own)
			// For order: what is on disk.
			if r.sessions[d].imports, err = r.builder.Imports(d); err != nil {
				failed(err)
				return false
			}
		}
		return true
	}
	if !look(false) {
		return false
	}
	// New packages that nothing imports after all.
	for again := true; again; {
		again = false
		for d, s := range r.sessions {
			if s.added && len(r.importers(s.importPath)) == 0 {
				delete(r.sessions, d)
				delete(r.pending, d)
				delete(r.seen, d)
				r.embeds.drop(d)
				r.dirs = slices.DeleteFunc(r.dirs, func(dd string) bool { return dd == d })
				again = true
			}
		}
	}
	return look(true)
}

// add starts to watch the packages in own that are new, to be compiled with
// the pending ones.
func (r *runner) add(own map[string]string) {
	for d, pkg := range own {
		if r.sessions[d] != nil || r.agent[pkg] {
			continue
		}
		r.added++
		r.sessions[d] = &session{pid: r.app.cmd.Process.Pid, instance: &r.app.instance, dir: d, builder: r.builder, importPath: pkg, added: true, interrupts: r.sigs,
			base: filepath.Join(r.tmp, fmt.Sprintf("added-%d.o", r.added))}
		r.pending[d] = true
		r.dirs = append(r.dirs, d)
		r.seen[d] = r.watch.snapshot([]string{d})[d]
	}
	slices.Sort(r.dirs)
}

// failed reports an error; compiler output goes under it.
func failed(err error) {
	emitError(err)
	var ce *build.CompileError
	if errors.As(err, &ce) {
		fail("compile error")
		detail(ce.Msg)
		return
	}
	msg := strings.TrimSpace(err.Error())
	first, rest, _ := strings.Cut(msg, "\n")
	fail("%s", first)
	if rest != "" {
		detail(rest)
	}
}

// restartNow restarts the program, saying why, or reports why it could not.
// Embedded files that changed are a reason of their own.
func (r *runner) restartNow(why ...string) {
	why = slices.Concat(r.embeds.reasons(), why)
	restarting("restarting (state is lost)")
	for _, w := range why {
		detail(w)
	}
	emit("restarting", restartingEvent{why})
	if err := r.restart(); err != nil {
		r.failed(err)
	}
}

// failed reports why the program could not be started.
func (r *runner) failed(err error) {
	var in interrupted
	if errors.As(err, &in) {
		r.sigs <- in.sig // the main loop ends hgo
		return
	}
	failed(err)
	idle("waiting for the next save")
	emit("waiting", noDetails{})
}

// order returns the program's package directories, each after the packages
// it imports.
func (r *runner) order() []string {
	byPath := map[string]string{}
	for d, s := range r.sessions {
		if s.importPath != "" {
			byPath[s.importPath] = d
		}
	}
	var out []string
	seen := map[string]bool{}
	var visit func(d string)
	visit = func(d string) {
		if seen[d] {
			return
		}
		seen[d] = true
		for _, imp := range r.sessions[d].imports {
			if dd, ok := byPath[imp]; ok {
				visit(dd)
			}
		}
		out = append(out, d)
	}
	for _, d := range r.dirs {
		visit(d)
	}
	return out
}

// importers returns the directories of the program's packages that import
// pkg.
func (r *runner) importers(pkg string) []string {
	var out []string
	for d, s := range r.sessions {
		if slices.Contains(s.imports, pkg) {
			out = append(out, d)
		}
	}
	return out
}

// runner owns the program being developed: it builds, starts and restarts it.
type runner struct {
	goBin, dir, bin string
	tmp             string // removed on exit: the binary, baselines, patch objects
	args            []string
	app             *process // nil while the last build failed
	builder         *build.Builder
	dev             *devBuild
	opts            devOptions
	ldflags         string              // the user's, added to hgo's own
	debug           bool                // build without optimizations
	dirs            []string            // the program's own packages, watched for edits
	sessions        map[string]*session // by package directory
	methods         methodSets          // changed since the program started
	pending         map[string]bool     // changed packages not patched yet
	added           int                 // how many packages add added
	agent           map[string]bool     // the agent's packages, if the go command counts them as the program's
	watch           watcher
	embeds          embeds
	seen            map[string]string // the state of dirs that was built or patched last
	sigs            chan os.Signal
	hook            *hook // -on-patch; nil without it, and until the program first ran
}

// process is a running program.
type process struct {
	cmd  *exec.Cmd
	done chan struct{} // closed when the program has exited
	err  error         // its exit status, once done is closed

	instance string      // proto.Response.Instance, once it has a patch
	socket   os.FileInfo // its agent's socket when hgo last looked (replaced)
	asked    chan answer // the answer about a later socket, once there is one (replaced)
}

func startProcess(bin string, args []string) (*process, error) {
	p := &process{cmd: exec.Command(bin, args...), done: make(chan struct{})}
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	if events != nil {
		p.cmd.Stdout = os.Stderr
	}
	if err := p.cmd.Start(); err != nil {
		return nil, err
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// kill kills the program and waits for it to exit.
func (p *process) kill() {
	_ = p.cmd.Process.Kill()
	for ended := false; !ended; {
		select {
		case <-p.done:
			ended = true
		case <-time.After(agentCheck):
			// The system tells a debugger first that the program ended, and
			// hgo only once the debugger has asked.
			ended = debugged(p.cmd.Process.Pid)
		}
	}
	p.cleanup()
}

// cleanup removes what the program's agent leaves behind when it is killed.
func (p *process) cleanup() {
	_ = os.Remove(proto.SocketPath(p.cmd.Process.Pid))
	_ = os.Remove(proto.FailurePath(p.cmd.Process.Pid))
}

// exitError turns the program's exit status into hgo's: the same exit code,
// with no message.
func (p *process) exitError() error {
	select {
	case <-p.done:
	default: // killed, but a debugger still holds it
		return interrupted{syscall.SIGKILL}.exitCode()
	}
	var ee *exec.ExitError
	if errors.As(p.err, &ee) {
		code := ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			code = 128 + int(ws.Signal())
		}
		if code > 0 {
			return exitCode(code)
		}
		return exitCode(1)
	}
	return p.err
}

// exited is exitError, for a program that hgo does not start again.
func (p *process) exited() error {
	err := p.exitError()
	var code exitCode
	if err != nil && !errors.As(err, &code) {
		code = 1 // as main does
	}
	emit("exited", exitedEvent{int(code)})
	return err
}

// exitCode makes hgo exit with that code and no message.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// interrupted is returned when a signal for hgo ends what it was doing.
type interrupted struct{ sig os.Signal }

func (e interrupted) Error() string { return e.sig.String() }

// exitCode is what a shell reports for a program the signal killed.
func (e interrupted) exitCode() exitCode {
	if s, ok := e.sig.(syscall.Signal); ok {
		return exitCode(128 + int(s))
	}
	return 1
}

func (r *runner) build() error {
	step("building %s", relDir(r.dir))
	emit("building", buildingEvent{relDir(r.dir), r.dir})
	args := append(append(append([]string{"build"}, devFlags(r.ldflags, r.debug)...), r.dev.Flags...), "-o", r.bin, ".")
	b := exec.Command(r.goBin, args...)
	b.Dir, b.Stdout, b.Stderr = r.dir, os.Stderr, os.Stderr
	var output bytes.Buffer
	if events != nil {
		w := io.MultiWriter(os.Stderr, &output)
		b.Stdout, b.Stderr = w, w
		b.WaitDelay = time.Second // a killed go command leaves compilers that hold the pipe
	}
	// In a folder of our own: a build that a signal ends leaves its files.
	// Environ has PWD=r.dir, without which the go command would not know a
	// folder with a symbolic link in its path by the name hgo has for it.
	b.Env = append(append(b.Environ(), r.dev.Env...), "GOTMPDIR="+r.tmp, "TMPDIR="+r.tmp, "TMP="+r.tmp, "TEMP="+r.tmp)
	if err := b.Start(); err != nil {
		return &buildError{err: err}
	}
	finished := make(chan error, 1)
	go func() { finished <- b.Wait() }()
	select {
	case err := <-finished:
		// The build worked, but left a process that holds the pipe, a compiler
		// cache's server for one.
		if err != nil && !errors.Is(err, exec.ErrWaitDelay) {
			select {
			case sig := <-r.sigs: // Ctrl-C ended the build too
				return interrupted{sig}
			default:
			}
			return &buildError{err, output.String(), r.dir}
		}
		return nil
	case sig := <-r.sigs:
		// Not an interrupt: on that the go command first finishes what it
		// is compiling, which can take many seconds.
		_ = b.Process.Kill()
		<-finished
		return interrupted{sig}
	}
}

// removeTemp removes hgo's temporary folder. A compiler that outlives its go
// command for a moment may still be writing there.
func removeTemp(dir string) {
	for range 20 {
		if os.RemoveAll(dir) == nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// errSaved means that a file was saved while the program was built or started:
// it does not run the code on disk, and hgo does not know what it runs.
var errSaved = errors.New("a file was saved meanwhile")

// start builds and starts the program, and does it again if a file is saved
// while it does: patches are only right for a program built from known code.
func (r *runner) start() error {
	for {
		if err := r.startOnce(); err != errSaved {
			return err
		}
	}
}

// startOnce builds and starts the program, records the baseline objects and
// waits for the agent.
func (r *runner) startOnce() error {
	r.app = nil
	t0 := time.Now()
	r.seen = r.watch.snapshot(r.dirs)
	r.embeds.begin()
	// Again on every start: go.mod may have changed.
	dev, err := prepareDevBuild(r.goBin, r.dir, r.opts)
	if err != nil {
		return err
	}
	r.dev = dev
	if err := r.build(); err != nil {
		r.watchBroken(t0)
		return err
	}
	r.builder = &build.Builder{Go: r.goBin, GCFlags: gcflags(r.debug), ListFlags: dev.Flags, Env: dev.Env}
	own, err := r.builder.Load(r.dir)
	if err != nil {
		return err
	}
	r.agent = r.builder.Deps(agentPkg)
	maps.DeleteFunc(own, func(_, pkg string) bool { return r.agent[pkg] })
	r.watchDirs(own, t0)
	r.embeds.builtFrom(r.builder, r.dirs, t0)
	if r.saved() {
		return errSaved
	}
	r.embeds.remember()

	app, err := startProcess(r.bin, r.args)
	if err != nil {
		return err
	}
	if err := bindToHgo(app.cmd.Process); err != nil {
		warn("%v", err)
	}
	started := false
	defer func() {
		if !started { // do not leave the program running if hgo gives up
			app.stop()
		}
	}()

	if err := r.baselines(own, app); err != nil {
		if r.saved() {
			return errSaved // half of an edit, maybe
		}
		return err
	}
	if r.saved() {
		return errSaved
	}
	if err := r.waitForAgent(app); err != nil {
		return err
	}
	started = true
	r.app, r.pending = app, map[string]bool{}
	ready("watching %s · %s · pid %d", relDir(r.dir), plural(len(r.dirs), "package", "packages"), app.cmd.Process.Pid)
	emit("watching", watchingEvent{relDir(r.dir), r.dir, app.cmd.Process.Pid, len(r.dirs)})
	r.hook.live(change{restarted: true, pid: app.cmd.Process.Pid})
	return nil
}

// watchDirs makes own the packages to watch. r.seen gets the state that the
// build at t0 started from; for a package that was not watched yet, that is
// its state now unless a file in it was saved since.
func (r *runner) watchDirs(own map[string]string, t0 time.Time) {
	r.dirs = slices.Sorted(maps.Keys(own))
	now := r.watch.snapshot(r.dirs)
	seen := make(map[string]string, len(now))
	for d, state := range now {
		if before, ok := r.seen[d]; ok {
			state = before
		} else if savedSince(d, t0) {
			state = "" // not what is there now
		}
		seen[d] = state
	}
	r.seen = seen
}

// saved reports whether a file changed since the state in r.seen.
func (r *runner) saved() bool {
	if !maps.Equal(r.watch.snapshot(r.dirs), r.seen) {
		return true
	}
	t0 := time.Now()
	defer func() { r.watch.cost += time.Since(t0) }()
	return r.embeds.saved()
}

// watchBroken updates the packages to watch after a build at t0 failed: the
// mistake can be in a package that the program did not have before.
func (r *runner) watchBroken(t0 time.Time) {
	own, patterns := r.imported(r.dir)
	for d := range r.seen { // the ones before too: the build could not tell
		if _, ok := own[d]; !ok {
			own[d] = ""
		}
	}
	r.watchDirs(own, t0)
	r.embeds.expect(patterns, t0)
}

// imported returns the program's own packages that the package in dir is
// built from, itself included, like Builder.Own, but also if they do not
// compile, and the patterns of what they embed.
func (r *runner) imported(dir string) (own map[string]string, patterns map[string][]string) {
	own, patterns = map[string]string{}, map[string][]string{}
	out, err := goOutput(r.goBin, dir, r.dev.Env, append(append([]string{"list", "-e", "-deps"}, r.dev.Flags...),
		"-json=ImportPath,Dir,Module,EmbedPatterns", ".")...)
	if err != nil {
		return own, patterns
	}
	for dec := json.NewDecoder(strings.NewReader(out)); ; {
		var p struct {
			ImportPath, Dir string
			EmbedPatterns   []string
			Module          *struct{ Main bool }
		}
		if dec.Decode(&p) != nil {
			return own, patterns
		}
		if p.Module != nil && p.Module.Main && p.Dir != "" && !r.agent[p.ImportPath] {
			own[p.Dir], patterns[p.Dir] = p.ImportPath, p.EmbedPatterns
		}
	}
}

// baselines compiles every package of the program as it was built, each
// after the packages it imports, so all are compiled against the same code.
func (r *runner) baselines(own map[string]string, app *process) error {
	out, err := os.MkdirTemp(r.tmp, "base-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(out)
	r.cleanup()
	dirs := r.dirs
	r.sessions, r.methods = map[string]*session{}, methodSets{dynamic: r.methods.dynamic}
	for i, d := range dirs {
		imports, err := r.builder.Imports(d)
		if err != nil {
			return err
		}
		r.sessions[d] = &session{pid: app.cmd.Process.Pid, instance: &app.instance, dir: d, builder: r.builder, importPath: own[d], imports: imports, interrupts: r.sigs,
			base: filepath.Join(r.tmp, fmt.Sprintf("base-%d.o", i))}
	}
	// Compile level by level: a package's dependencies are done first, and
	// the packages of one level in parallel.
	done := map[string]bool{}
	overrides := map[string]string{}
	var mu sync.Mutex
	for len(done) < len(dirs) {
		var level []string
		for _, d := range r.order() {
			if done[d] {
				continue
			}
			ready := true
			for _, imp := range r.sessions[d].imports {
				for dd, s := range r.sessions {
					if s.importPath == imp && !done[dd] {
						ready = false
					}
				}
			}
			if ready {
				level = append(level, d)
			}
		}
		if len(level) == 0 {
			return errors.New("import cycle among the program's packages")
		}
		ov := maps.Clone(overrides)
		errs := make(chan error, len(level))
		for _, d := range level {
			go func() {
				s := r.sessions[d]
				err := s.baseline(out, ov)
				if err == nil && !s.cgo {
					mu.Lock()
					overrides[s.importPath] = s.base
					mu.Unlock()
				}
				errs <- err
			}()
		}
		var first error
		for range level {
			if err := <-errs; err != nil && first == nil {
				first = err
			}
		}
		if first != nil {
			return first
		}
		for _, d := range level {
			done[d] = true
		}
	}
	return nil
}

// stop handles a signal for hgo: the program gets it too and hgo waits for
// it to exit. A second signal, or 5 seconds, kills it.
func (r *runner) stop(sig os.Signal) error {
	if r.app == nil {
		return interrupted{sig}.exitCode()
	}
	// Ctrl-C in a terminal reaches every process in the foreground group,
	// the program included: passing it on would deliver it twice.
	if sig != os.Interrupt || !interruptReachesChild() {
		if sig == syscall.SIGHUP {
			sig = syscall.SIGTERM // what programs shut down on; they may ignore SIGHUP
		}
		if err := r.app.cmd.Process.Signal(sig); err != nil {
			_ = r.app.cmd.Process.Kill() // Windows can't send signals
		}
	}
	select {
	case <-r.app.done:
	case <-r.sigs:
		r.app.kill()
	case <-time.After(5 * time.Second):
		warn("program did not exit, killing it")
		r.app.kill()
	}
	r.app.cleanup()
	return r.app.exited()
}

// stop asks the program to exit, kills it if it has not within 3 seconds, and
// waits for it.
func (p *process) stop() {
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		_ = p.cmd.Process.Kill() // Windows can't send SIGTERM
	}
	select {
	case <-p.done:
	case <-time.After(3 * time.Second):
		p.kill()
	}
	p.cleanup()
}

// restart stops the program and starts a fresh build of it.
func (r *runner) restart() error {
	app := r.app
	r.app = nil
	if app != nil {
		app.stop()
	}
	return r.start()
}

func (r *runner) cleanup() {
	for _, s := range r.sessions {
		os.Remove(s.base)
	}
}

// waitForAgent waits until the agent listens. It starts with the program's
// packages, in the order Go initializes them, and one before it can take its
// time (to connect to a database, say): there is no limit while the program
// runs.
func (r *runner) waitForAgent(p *process) error {
	pid := p.cmd.Process.Pid
	t0 := time.Now()
	slow := false
	for {
		if fi, err := os.Lstat(proto.SocketPath(pid)); err == nil { // Lstat: Windows can't Stat a socket
			p.socket = fi
			return nil
		}
		if why, err := os.ReadFile(proto.FailurePath(pid)); err == nil {
			return fmt.Errorf("the agent could not start: %s", why)
		}
		if !slow && time.Since(t0) > 5*time.Second {
			slow = true
			step("waiting for the program's packages to initialize")
		}
		wait := 25 * time.Millisecond
		if slow {
			wait = max(wait, r.watch.interval(wait))
		}
		select {
		case <-p.done:
			p.cleanup()
			if err := p.exited(); err != nil {
				return fmt.Errorf("program exited before the agent started (%w)", err)
			}
			return fmt.Errorf("program exited before the agent started (%w)", exitCode(0))
		case sig := <-r.sigs:
			return interrupted{sig}
		case <-time.After(wait):
		}
		if slow && r.saved() {
			step("saved: starting over")
			return errSaved
		}
	}
}

// relDir shortens dir for messages.
func relDir(dir string) string {
	if wd, err := os.Getwd(); err == nil {
		if rel, err := filepath.Rel(wd, dir); err == nil && !strings.HasPrefix(rel, "..") {
			if rel == "." {
				return rel
			}
			return "." + string(filepath.Separator) + rel
		}
	}
	return dir
}

// exeSuffix is ".exe" on Windows, where a program needs it to start.
func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}
