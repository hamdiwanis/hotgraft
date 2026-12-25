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

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	goBin := fs.String("go", "go", "go command used to build and patch")
	poll := fs.Duration("poll", 20*time.Millisecond, "how often to check files for changes")
	onPatch := fs.String("on-patch", "", "shell command to run after each save that is live, patched or with a restart")
	jsonOut := fs.Bool("json", false, "write events to standard output, one JSON object per line; the program's standard output goes to standard error")
	fs.BoolVar(&verbose, "v", verbose, "print timings, loaded packages and code pool use, and what go build -v prints")
	flags := newBuildFlags(fs)
	fs.BoolVar(&flags.debug, "debug", false, "turn off optimizations, for debuggers: slower, but every variable can be inspected; -gcflags='all=-N -l' is the same")
	fs.Usage = func() { flagUsage(fs, "hgo run [flags] PKG [ARGS...]", buildFlagUsage) }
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
	flags.names, flags.debugGiven = verbose && given(fs, "v"), given(fs, "debug")
	if err := flags.read(*goBin); err != nil {
		return err
	}
	dir, err := packageDir(*goBin, fs.Arg(0), flags.devOptions().flags())
	if err != nil {
		return err
	}

	tmp, err := os.MkdirTemp("", "hotgraft-")
	if err != nil {
		return err
	}
	if flags.on("work") {
		fmt.Fprintf(os.Stderr, "WORK=%s\n", tmp)
	} else {
		defer removeTemp(tmp)
	}
	bin, err := flags.output(tmp, dir)
	if err != nil {
		return err
	}
	r := &runner{goBin: *goBin, dir: dir, args: fs.Args()[1:], flags: flags, tmp: tmp, bin: bin, sigs: sigs,
		outlives: *jsonOut || isTerminal(uintptr(syscall.Stdin)) || isTerminal(uintptr(syscall.Stderr))}
	// Catch signals before starting the program: a program started while
	// hgo still ignores SIGINT (as a background job of a script does) would
	// inherit that and ignore Ctrl-C too.
	signal.Notify(r.sigs, os.Interrupt, syscall.SIGTERM)
	if !signal.Ignored(syscall.SIGHUP) { // it is under nohup
		signal.Notify(r.sigs, syscall.SIGHUP) // the terminal was closed
	}
	r.control = newControl(dir)
	defer r.control.close()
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
		select {
		case <-r.exited():
			if r.crashed() {
				r.embeds.begin() // or a program that writes to what it embeds could crash and start forever
				idle("waiting for the next save")
				emit("waiting", noDetails{})
				continue
			}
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
		case <-r.control.requests():
			r.asked()
			continue
		case <-time.After(r.watch.interval(*poll)):
		}
		if r.app != nil && r.why == nil && r.app.replaced() {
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
		select {
		case <-r.exited():
			continue // that comes first: what the program wrote before is not a save
		default:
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
			// The last build failed, or the program crashed: try again with
			// this save.
			if err := r.start(); err != nil {
				r.failed(err)
			}
			continue
		}
		if r.why != nil { // the same, and the old program goes on
			r.restart(r.why)
			continue
		}
		if r.dev.overlay.changed() {
			r.restartNow("overlay changed: " + relDir(r.dev.overlay.file))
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
func packageDir(goBin, arg string, flags []string) (string, error) {
	if fi, err := os.Stat(arg); err == nil && fi.IsDir() {
		return filepath.Abs(arg)
	}
	if strings.HasSuffix(arg, ".go") {
		return "", fmt.Errorf("hgo run takes a package (a directory or import path), not files: try hgo run %s", filepath.Dir(arg))
	}
	out, err := goOutput(goBin, ".", nil, append(append([]string{"list"}, flags...), "-f", "{{.Dir}}", arg)...)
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
// patched. So does a change of an embedded file. The packages are patched all
// at once. Nothing is patched, and the program keeps running, unless every
// package compiles; packages that did not compile are tried again with the next
// save.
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
		if !r.flags.on("work") {
			os.RemoveAll(out)
		}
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
		c.same = !r.pending[d] && !stale[d]
		if c.api != s.api || stale[d] {
			// Importers compiled the old constants, types or generic code,
			// and theirs did through them.
			for _, dd := range r.importers(s.importPath) {
				todo[dd], stale[dd] = true, true
			}
		} else if users := r.importers(s.importPath); len(users) > 0 && !s.added && weaker(s.base, c.res.Object) {
			// They may pass on the addresses of variables on their stacks.
			for _, dd := range users {
				todo[dd] = true
			}
		}
		all = append(all, c)
	}
	if len(r.embeds.why) > 0 {
		r.restartNow()
		return
	}

	replaced, err := r.signatures.replace(r.sessions, all)
	if err != nil {
		failed(err)
		return
	}
	edits := make([]edit, len(all))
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
		edits[i] = edit{c, d}
	}
	var remains []diff.Remains
	for _, s := range r.sessions {
		remains = append(remains, s.remains)
	}
	left, why := escapes(edits, remains)
	if len(why) > 0 {
		r.restartNow(why...)
		return
	}
	for _, e := range edits {
		r.methods.add(e.d.Methods)
	}
	k := known{pid: r.app.cmd.Process.Pid, instance: r.app.instance, archives: r.builder.Archives(), own: overrides, linked: r.builder.Linked, all: true, interrupts: r.sigs}
	if err = r.methods.check(k); err == nil {
		err = r.signatures.check(replaced, &r.methods, k, all)
	}
	if err != nil {
		r.refused(err)
		return
	}
	patched, err := apply(edits, r.affected(all), left)
	if err != nil {
		r.refused(err)
		return
	}
	var old []string
	for _, e := range edits {
		old = append(old, e.d.Kept...)
	}
	r.signatures.patched(replaced, edits)
	// An instance of a generic function is in every package using it.
	old = sortedOnce(old)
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
// signal for hgo came meanwhile. Then the changes stay in r.pending. If the
// program crashed, they are what it is started again with.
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
			select { // the agent may be gone with the program
			case <-r.exited():
				if r.crashed() {
					if err := r.start(); err != nil {
						r.failed(err)
					}
				}
				return
			case <-time.After(moment):
			}
		}
		r.restartNow(why...)
	}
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
				case r.dev.changed() || r.dev.completed(d):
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
	r.restart(slices.Concat(r.embeds.reasons(), why))
}

// restart builds the program and starts it in the place of the one that runs,
// which goes on until the build is done, and after it if it fails.
func (r *runner) restart(why []string) {
	restarting("restarting (state is lost)")
	for _, w := range why {
		detail(w)
	}
	emit("restarting", restartingEvent{why})
	r.why = why
	if err := r.start(); err != nil {
		r.failed(err)
	}
}

// moment is how long hgo waits for the end of a program that may just have got
// a signal.
var moment = 200 * time.Millisecond

// failed reports why the program could not be started.
func (r *runner) failed(err error) {
	var in interrupted
	if errors.As(err, &in) {
		r.sigs <- in.sig // the main loop ends hgo
		return
	}
	if err == errEnded {
		return // so does this
	}
	r.control.failed(err)
	if r.app != nil {
		// What ended the build may have ended the program too, as Ctrl-C does.
		select {
		case <-r.exited():
			failed(err)
			return
		case sig := <-r.sigs:
			r.sigs <- sig
			return
		case <-time.After(moment):
		}
		failed(err)
		idle("the old program goes on, waiting for the next save")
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

// affected returns the import paths of the packages in cs, and of those that
// import one, directly or not.
func (r *runner) affected(cs []*compiled) []string {
	seen := map[string]bool{}
	var add func(pkg string)
	add = func(pkg string) {
		if pkg == "" || seen[pkg] {
			return
		}
		seen[pkg] = true
		for _, d := range r.importers(pkg) {
			add(r.sessions[d].importPath)
		}
	}
	for _, c := range cs {
		add(c.res.ImportPath)
	}
	return slices.Sorted(maps.Keys(seen))
}

// runner owns the program being developed: it builds, starts and restarts it.
type runner struct {
	goBin, dir, bin string
	tmp             string // removed on exit: the binary, baselines, patch objects
	args            []string
	outlives        bool     // a program that crashes: hgo waits for the next save then
	app             *process // nil if it could not be started, or crashed
	why             []string // the reasons for a restart that is not done: until then app can't be patched, since the rest here is about the new build
	builder         *build.Builder
	dev             *devBuild
	flags           *buildFlags         // the user's
	built           bool                // go build ran before
	dirs            []string            // the program's own packages, watched for edits
	sessions        map[string]*session // by package directory
	methods         methodSets          // changed since the program started
	signatures      signatures
	pending         map[string]bool // changed packages not patched yet
	added           int             // how many packages add added
	agent           map[string]bool // the agent's packages, if the go command counts them as the program's
	watch           watcher
	embeds          embeds
	seen            map[string]string // the state of dirs that was built or patched last
	sigs            chan os.Signal
	hook            *hook // -on-patch; nil without it, and until the program first ran
	control         *control
}

// exited returns a channel that is closed when the program that runs has ended.
func (r *runner) exited() <-chan struct{} {
	if r.app == nil {
		return nil
	}
	return r.app.done
}

// process is a running program.
type process struct {
	cmd       *exec.Cmd
	done      chan struct{} // closed when the program has exited
	err       error         // its exit status, once done is closed
	crash     *crash        // then too, if it crashed and hgo looks at that
	crashFile string        // see proto.CrashPath

	instance string      // proto.Response.Instance, once it has a patch
	socket   os.FileInfo // its agent's socket when hgo last looked (replaced)
	asked    chan answer // the answer about a later socket, once there is one (replaced)
}

// startProcess starts a program. If crashes is set, hgo wants to know if it ends
// with one.
func startProcess(bin string, args []string, crashes bool) (*process, error) {
	p := &process{cmd: exec.Command(bin, args...), done: make(chan struct{})}
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	p.cmd.Env = userEnv(p.cmd)
	if events != nil {
		p.cmd.Stdout = os.Stderr
	}
	if crashes {
		p.crashFile = newCrashFile()
	}
	if err := p.cmd.Start(); err != nil {
		_ = os.Remove(p.crashFile)
		return nil, err
	}
	go func() {
		p.err = p.cmd.Wait()
		if crashes {
			p.crash = readCrash(p.err, p.crashFile)
		}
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

// cleanup removes what a program that has ended leaves behind for hgo.
func (p *process) cleanup() {
	_ = os.Remove(p.crashFile)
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

// build builds the program to the file out. It gives up if the program that runs
// meanwhile ends and hgo ends with it.
func (r *runner) build(out string) error {
	step("building %s", relDir(r.dir))
	emit("building", buildingEvent{relDir(r.dir), r.dir})
	args := slices.Concat([]string{"build", "-gcflags=all=" + r.flags.gcflags(), r.flags.ldflags()}, r.dev.Flags, r.flags.building(!r.built), []string{"-o", out, "."})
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
wait:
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
		r.built = true
		return nil
	case sig := <-r.sigs:
		// Not an interrupt: on that the go command first finishes what it
		// is compiling, which can take many seconds.
		_ = b.Process.Kill()
		<-finished
		return interrupted{sig}
	case <-r.exited():
		if r.crashed() {
			goto wait // the build is for a save, which gets its program
		}
		_ = b.Process.Kill()
		<-finished
		return errEnded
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

// errEnded means that the old program ended by itself while the new one was
// built. That ends hgo, as it does at any other time.
var errEnded = errors.New("the program exited")

// start builds and starts the program, and does it again if a file is saved
// while it does: patches are only right for a program built from known code.
func (r *runner) start() error {
	for tries := 1; ; tries++ {
		if err := r.startOnce(); err != errSaved {
			return err
		}
		if tries == 3 && r.app != nil {
			// The old program may be what saves, to a folder that it embeds.
			r.app.stop()
			r.app = nil
		}
	}
}

// startOnce builds the program, stops the one that runs, if there is one, and
// starts the new one. Then it records the baseline objects and waits for the
// agent.
func (r *runner) startOnce() error {
	t0 := time.Now()
	opts := r.flags.devOptions()
	err := r.readOverlay(&opts.Overlay)
	r.embeds.begin()
	if err != nil {
		return err
	}
	// Again on every start: go.mod may have changed.
	dev, err := prepareDevBuild(r.goBin, r.dir, opts)
	if err != nil {
		return err
	}
	r.dev = dev
	out := r.bin
	if r.app != nil {
		// It needs its file: Windows can't replace one that runs, and the agent,
		// a debugger and hgo patch read it.
		out = filepath.Join(r.tmp, "next", filepath.Base(r.bin))
	}
	if err := r.build(out); err != nil {
		r.watchBroken(t0)
		return err
	}
	r.builder = &build.Builder{Go: r.goBin, GCFlags: r.flags.gcflags(), ListFlags: dev.Flags, Env: dev.Env, Flags: r.flags.forPatches()}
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

	select {
	case <-r.exited():
		if !r.crashed() {
			return errEnded
		}
	default:
	}
	if r.app != nil {
		r.app.stop() // now, since it can hold a port that the new one needs
		r.app = nil
	}
	if out != r.bin {
		if err := install(out, r.bin); err != nil {
			return err
		}
	}
	app, err := startProcess(r.bin, r.args, r.outlives)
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
			r.embeds.begin() // what it wrote is not a save
		}
	}()

	err = r.baselines(own, app)
	if r.savedSource() {
		return errSaved // if there is an err, it can be for half of an edit
	}
	if err != nil {
		return err
	}
	if err := r.waitForAgent(app); err != nil {
		return err
	}
	started = true
	r.app, r.why, r.pending = app, nil, map[string]bool{}
	wrote := r.embeds.started() // first: what is saved after the next line counts
	ready("watching %s · %s · pid %d", relDir(r.dir), plural(len(r.dirs), "package", "packages"), app.cmd.Process.Pid)
	emit("watching", watchingEvent{relDir(r.dir), r.dir, app.cmd.Process.Pid, len(r.dirs)})
	if len(wrote) > 0 {
		warn("changed while the program started, which does not count as a save: %s", few(wrote))
	}
	r.control.started(app.cmd.Process.Pid)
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

// savedSource reports whether a source file changed since the state in r.seen.
func (r *runner) savedSource() bool { return !maps.Equal(r.watch.snapshot(r.dirs), r.seen) }

// saved is savedSource, for embedded files too.
func (r *runner) saved() bool {
	if r.savedSource() {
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
		if _, ok := own[d]; !ok && d != r.watch.file {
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
	if !r.flags.on("work") {
		defer os.RemoveAll(out)
	}
	r.cleanup()
	dirs := r.dirs
	r.sessions, r.methods, r.signatures = map[string]*session{}, methodSets{dynamic: r.methods.dynamic}, signatures{}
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
		free := make(chan struct{}, r.builder.Flags.Jobs())
		for _, d := range level {
			go func() {
				free <- struct{}{}
				defer func() { <-free }()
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

// install moves the file from, a program, to the place of one that has stopped.
func install(from, to string) error {
	if runtime.GOOS == "windows" {
		// A debugger may still have it open: then it can be moved, but not
		// replaced. go build does the same.
		_ = os.Remove(to + "~")
		_ = os.Rename(to, to+"~")
		defer os.Remove(to + "~")
	}
	if os.Rename(from, to) == nil {
		return nil
	}
	// -o names another disk. The copy has to be a new file: macOS kills a
	// program whose file was written over.
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	if err := os.Remove(to); err != nil && !os.IsNotExist(err) {
		return err
	}
	dst, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o777) // as go build
	if err != nil {
		return err
	}
	_, err = io.Copy(dst, src)
	return errors.Join(err, dst.Close())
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
		if slow && r.savedSource() {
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
