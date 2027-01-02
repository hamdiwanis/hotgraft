package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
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
	flags.structFieldsFlag(fs)
	flags.liveEmbedsFlag(fs)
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
	r := &runner{goBin: *goBin, dir: dir, args: fs.Args()[1:], flags: flags, poll: *poll, tmp: tmp, bin: bin, sigs: sigs,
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

	return r.loop()
}

// loop patches or restarts the program after each save, until it exits or a
// signal ends hgo.
func (r *runner) loop() error {
	for {
		if r.tests != nil && r.tests.live && r.app != nil {
			if stop, err := r.tests.run(r); stop {
				return err
			}
			continue
		}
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
		case old := <-r.looked():
			r.still = nil
			stillOld(old)
			continue
		case <-time.After(r.watch.interval(r.poll)):
		}
		if r.app != nil && r.why == nil && r.app.replaced() {
			r.restartNow("the program replaced itself (exec) and runs without the earlier patches")
			continue
		}
		r.updateDebugInfo()
		cur := r.look()
		if !r.lookAtEmbeds(r.poll) && maps.Equal(cur, r.seen) {
			continue
		}
		changed, ended := r.settle(cur, 3*time.Second)
		if ended {
			continue // that comes first: what the program wrote before is not a save
		}
		r.forgetLook()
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
			r.restartNow(r.dev.overlay.why())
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
	// Windows leaves out dots at the end of a name, so ./... would be a folder.
	if fi, err := os.Stat(arg); err == nil && fi.IsDir() && !strings.Contains(arg, "...") {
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

// settle waits until the files stop changing, of which cur is the state: an
// editor (or a script) that truncates and then writes would otherwise be seen
// mid-save. It returns the packages that changed and takes their state for
// seen. After limit it goes on anyway: something may write all the time. ended
// means that the program has ended meanwhile; then it does neither.
func (r *runner) settle(cur map[string]string, limit time.Duration) (changed []string, ended bool) {
	for t0 := time.Now(); ; {
		time.Sleep(r.embeds.settle(r.poll))
		next := r.look()
		// All embedded files, however many: one that was saved together with
		// Go code would be found after the patch.
		embeds := r.embeds.look(time.Now().Add(time.Minute)) && r.embeds.refresh()
		same := !embeds && maps.Equal(next, cur)
		cur = next
		if same || time.Since(t0) > limit {
			break
		}
	}
	if r.ended() {
		return nil, true
	}
	changed = r.differing(cur)
	// What is compiled next is at least as new as this. A save made
	// meanwhile differs from it, so the next look finds it.
	r.seen = cur
	return changed, false
}

// differing returns the packages whose state in cur is not the one in r.seen.
func (r *runner) differing(cur map[string]string) []string {
	return slices.DeleteFunc(slices.Clone(r.dirs), func(d string) bool { return cur[d] == r.seen[d] })
}

// patch compiles the packages in dirs, which were saved, those that wait since
// an earlier save, and those that have to be compiled again because of them.
// Then it patches the program with all of them at once, or restarts it.
//
// The compiler reads the files one after another while others may be saved. If
// that happens, the code compiled may be old here and new there, a mix that
// was never on disk, and whatever is wrong with it may be put right already.
// So nothing comes of it, not even an error message: patch starts over.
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := &work{ctx: ctx, out: out, done: map[string]*compiled{}}
	defer func() {
		// By now the patch is live. The report about its closures may still
		// be under way, and needs the files.
		for _, c := range w.all {
			c.res.Captures()
		}
		r.updateDebugInfo()
		if !r.flags.on("work") {
			os.RemoveAll(out)
		}
	}()

	var edits []edit
	var methods methodSets
	try := 1
	for ; ; try++ {
		// Something may write files all the time, so look for that while
		// compiling only at first.
		w.stop = try < 3
		edits, err = r.compile(w)
		if err == nil {
			methods = r.methods.with(edits)
			k := known{pid: r.app.cmd.Process.Pid, instance: r.app.instance, archives: r.builder.Archives(), own: w.objects, linked: r.builder.Linked, all: true, answers: true, interrupts: r.sigs}
			if err = methods.check(k); err == nil {
				err = r.signatures.check(w.replaced, &methods, k, edits)
			}
			if err != nil {
				err = &refusedError{err}
			}
			r.methods.dynamic = methods.dynamic
		}
		if errors.As(err, new(interrupted)) {
			cancel()
			r.refused(err)
			return
		}
		if r.over() {
			cancel()
			if len(r.sigs) == 0 { // one ends hgo
				r.gone(0)
			}
			return
		}
		changed := r.savedSince(w, err)
		if len(changed) == 0 && !r.embeds.dirty && err != errSaved {
			break
		}
		// If only one package changes, what was compiled is what was on disk
		// when that one was. Embedded files have to be known, for the program
		// is told which ones changed.
		if try >= 3 && len(changed) <= 1 && !(w.embeds.can() && r.embeds.dirty) {
			break
		}
		if try == 10 && w.embeds.can() && r.embeds.dirty {
			err = needsRestart("embedded files change all the time")
			break
		}
		if try == 10 {
			warn("files change all the time in %s: the patch may have an old version of one with a new one of another", names(r.importPaths(changed)))
			break
		}
		saved, ended := r.settle(r.look(), time.Second)
		for _, d := range saved {
			r.pending[d] = true
		}
		if ended {
			cancel()
			r.gone(0)
			return
		}
		if r.dev.overlay.changed() {
			err = needsRestart(r.dev.overlay.why())
			break
		}
		moved, _ := r.embeds.compare()
		for _, d := range moved {
			r.pending[d] = true
		}
	}

	var patched, vars []string
	var at []proto.Frame
	files := r.embedFiles(edits)
	if err == nil {
		if patched, vars, at, err = apply(edits, r.affected(edits), w.left, w.layouts, methods.changed); err != nil {
			err = &refusedError{err}
		}
	}
	switch {
	case err != nil:
		cancel() // nobody needs the reports
	case try > 1:
		details("files were saved while hgo compiled: it started over")
	}
	var no *refusedError
	switch {
	case errors.As(err, &no):
		r.refused(err)
		return
	case errors.Is(err, errNeedsRestart):
		r.restartNow(reasons(err)...)
		return
	case err != nil:
		failed(err)
		return // keep r.pending: try again with the next save
	}
	r.methods = methods
	r.types.add(w.types)
	clear(r.pending)
	var old []string
	for _, e := range edits {
		if len(e.c.relayout.Relaid()) == 0 { // the agent has found none then
			old = append(old, e.d.Kept...)
		}
		if dir := e.c.s.dir; e.c.embeds != "" {
			r.embeds.accept(dir, r.builder.Embeds(dir))
		} else {
			r.embeds.patched(dir, r.builder.Embeds(dir), e.c.began)
		}
	}
	embeds := len(r.embeds.why) > 0
	r.embeds.why, r.embeds.files = nil, nil
	r.signatures.patched(w.replaced, edits)
	patched = r.tests.edited(patched)
	// An instance of a generic function is in every package using it.
	old = sortedOnce(old)
	if len(patched)+len(vars)+len(files) == 0 {
		if embeds {
			idle("saved, no embedded file changed")
		} else {
			idle("saved, no function bodies changed")
		}
		emit("unchanged", noDetails{})
		return
	}
	took := time.Since(t0)
	// Files have a list of their own: many functions would hide them.
	what := slices.DeleteFunc([]string{names(slices.Concat(patched, vars)), few(files)}, func(s string) bool { return s == "" })
	done("patched %s · %s", strings.Join(what, ", "), ms(took))
	kept(old)
	if len(files) > 0 && !w.embeds.told && !r.toldEmbeds {
		r.toldEmbeds = true
		detail("what the program made of embedded files before, such as parsed templates, stays as it was")
	}
	startup := r.startupOnly(edits, at) // can take a moment in a large program
	atStartup(startup)
	for _, e := range edits {
		vars = append(vars, embedVars(e.d)...)
	}
	emit("patched", patchedEvent{fullNames(patched), fullNames(vars), slices.Concat([]string{}, files), float64(took.Microseconds()) / 1000, fullNames(old), fullNames(startup)})
	r.live(change{pid: r.app.cmd.Process.Pid, funcs: patched, vars: vars, files: files})
	// Of the others, that they run on with their old code says less.
	if rest := slices.DeleteFunc(slices.Clone(patched), func(f string) bool { return slices.Contains(startup, f) }); len(rest) > 0 {
		r.lookLater(rest)
	}
}

// live is called when a save is live, by a patch or a restart.
func (r *runner) live(c change) {
	r.hook.live(c)
	if r.tests != nil {
		r.tests.live = true
	}
}

// refusedError is an error for runner.refused.
type refusedError struct{ error }

func (e *refusedError) Unwrap() error { return e.error }

// work is what patch has compiled so far.
type work struct {
	ctx     context.Context      // of all compilers
	out     string               // a temporary folder
	stop    bool                 // compile ends with errSaved once a file is saved
	all     []*compiled          // everything, also what is out of date by now
	done    map[string]*compiled // the newest of each package, by directory
	objects map[string]string    // the code to compile against and to patch, by import path
	// replaced is what the packages that compile returned replace, and left
	// the functions that must not be running then (escapes).
	replaced *diff.Replaced
	left     map[string]string
	types    genericTypes   // of the program with the new code
	layouts  *proto.Layouts // nil if no type gets another layout
	embeds   *liveEmbeds    // nil if no embedded file is to be patched in
}

// compile compiles the packages in r.pending and those that depend on them,
// and compares them with the running code. What w has is used again if it is
// still right. The error is a restartError if the program has to restart.
// Nothing changes for the program yet.
func (r *runner) compile(w *work) ([]edit, error) {
	r.builder.Refresh()
	if err := r.discover(time.Now()); err != nil {
		return nil, err
	}
	r.embeds.resolve(r.builder)
	var err error
	if w.embeds, err = r.liveEmbeds(); err != nil {
		return nil, err
	}
	// Compile against the code now running: the archives go list reported may
	// predate the program's own packages' last changes.
	w.objects = map[string]string{}
	for _, s := range r.sessions {
		if !s.cgo && s.importPath != "" {
			w.objects[s.importPath] = s.base
		}
	}
	todo := maps.Clone(r.pending)
	if w.embeds.can() {
		for d := range w.embeds.dirs {
			todo[d] = true
		}
	}
	stale := map[string]bool{} // imports, directly or not, a package whose API changed
	apis := map[string]string{}
	order, limit := r.order(), r.builder.Flags.Jobs()
	now := make([]*compiled, len(order)) // nil for the packages that stay
	var look time.Time
	saved := func() []string {
		switch t := time.Now(); {
		case r.over():
			return order
		case w.stop && t.After(look):
			look = t.Add(r.watch.interval(r.poll))
			// Not r.look: for hgo test, that writes the overlay which the go
			// commands may be reading. savedSince will find those saves.
			return r.differing(r.watch.snapshot(r.dirs))
		}
		return nil
	}
	err = inOrder(w.ctx, limit, order, r.dependencies(), saved, func(d string) (task, error) {
		s := r.sessions[d]
		against := r.against(s, apis)
		apis[s.importPath] = s.api + against
		if !todo[d] || s.cgo && len(r.embeds.why) > 0 && !w.embeds.can() { // restarts for that
			return nil, nil
		}
		if s.cgo {
			return nil, needsRestart(s.cgoWhy)
		}
		i, c, objects := slices.Index(order, d), w.done[d], maps.Clone(w.objects)
		imported := !s.added && len(r.importers(s.importPath)) > 0
		return func(ctx context.Context, cores int) error {
			if c == nil || c.against != against || c.embeds != w.embeds.state(d) || c.outdated(objects) || !r.builder.Current(c.res) {
				ctx, cancel := context.WithCancel(ctx)
				var err error
				c, err = s.compile(ctx, w.out, objects, cores)
				if ce := (*build.CgoError)(nil); errors.As(err, &ce) {
					err = needsRestart(ce.Error())
				}
				if err != nil {
					cancel()
					return err
				}
				c.against, c.embeds, c.cancel, c.deps = against, w.embeds.state(d), cancel, map[string]string{}
				for _, imp := range s.imports {
					if o, ok := objects[imp]; ok {
						c.deps[imp] = o
					}
				}
				c.weaker = imported && weaker(s.base, c.res.Object)
			}
			now[i] = c
			return nil
		}, nil
	}, func(d string) {
		s, c := r.sessions[d], now[slices.Index(order, d)]
		if old := w.done[d]; old != c {
			if old != nil {
				old.cancel()
			}
			w.all, w.done[d] = append(w.all, c), c
		}
		w.objects[c.res.ImportPath] = c.res.Object
		apis[c.res.ImportPath] = c.api + c.against
		if s.added {
			// Importers know from the object whether it has an init.
			apis[c.res.ImportPath] += c.res.Object
		}
		c.same = !r.pending[d] && !stale[d]
		if c.api != s.api || stale[d] {
			// Importers compiled the old constants, types or generic code,
			// and theirs did through them.
			for _, dd := range r.importers(s.importPath) {
				todo[dd], stale[dd] = true, true
			}
		} else if c.weaker {
			// They may pass on the addresses of variables on their stacks.
			for _, dd := range r.importers(s.importPath) {
				todo[dd] = true
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if len(r.embeds.why) > 0 && !w.embeds.can() {
		if w.embeds != nil {
			return nil, needsRestart(sortedOnce(w.embeds.why)...)
		}
		return nil, needsRestart()
	}

	all := slices.DeleteFunc(slices.Clone(now), func(c *compiled) bool { return c == nil })
	w.types = r.genericTypes(all)
	why, generics := r.types.changed(w.types, r.pkgPath, r.flags.structs)
	if len(why) > 0 {
		return nil, needsRestart(why...)
	}
	if w.replaced, err = r.signatures.replace(r.sessions, all); err != nil {
		return nil, err
	}
	if err := r.relayout(all, generics); err != nil {
		return nil, err
	}
	diffs := make([]*diff.Result, len(all))
	err = inOrder(w.ctx, limit, order, nil, saved, func(d string) (task, error) {
		i := slices.IndexFunc(all, func(c *compiled) bool { return c.s.dir == d })
		if i < 0 {
			return nil, nil
		}
		return func(context.Context, int) (err error) {
			diffs[i], err = all[i].s.check(all[i])
			return err
		}, nil
	}, func(string) {})
	if err != nil {
		return nil, err
	}
	edits := make([]edit, len(all))
	renamed := map[string]bool{}
	r.tests.checkAnew()
	for i, d := range diffs {
		if err := r.tests.check(r, all[i], d); err != nil {
			return nil, err
		}
		// Every package that uses an instance of a generic function has a
		// copy of it, but its closures get their new names once.
		maps.DeleteFunc(d.Closures, func(old, _ string) bool {
			again := renamed[old]
			renamed[old] = true
			return again
		})
		edits[i] = edit{all[i], d}
	}
	var remains []diff.Remains
	for _, s := range r.sessions {
		remains = append(remains, s.remains)
	}
	if w.left, why = escapes(edits, remains); len(why) > 0 {
		return nil, needsRestart(why...)
	}
	if w.layouts, err = structFields(edits, w.left, r.sessions); err != nil {
		return nil, err
	}
	sessions := slices.Collect(maps.Values(r.sessions))
	var once, others []string
	if slices.ContainsFunc(edits, func(e edit) bool { return len(e.d.Values) > 0 || e.computes() }) {
		if once, others, err = r.tests.setup(r); err != nil {
			return nil, err
		}
	}
	for _, e := range edits {
		e.c.inits, e.c.initObject = nil, "" // of an earlier round
		values := e.d.Values
		if e.computes() { // initsOf looks at the others
			of := e.ofInit()
			values = slices.DeleteFunc(slices.Clone(values), func(v diff.Value) bool { return slices.Contains(of, v.Name) })
		}
		if err := checkValues(e, values, edits, sessions, once); err != nil {
			return nil, &refusedError{err}
		}
	}
	for _, e := range edits {
		if err := checkEmbeds(e, edits, sessions); err != nil {
			return nil, err
		}
	}
	// A package waits for those that it imports: what these compute again is not
	// there before the patch is live.
	err = inOrder(w.ctx, limit, order, r.dependencies(), saved, func(d string) (task, error) {
		i := slices.IndexFunc(edits, func(e edit) bool { return e.c.s.dir == d })
		if i < 0 || !edits[i].computes() {
			return nil, nil
		}
		return func(ctx context.Context, cores int) error {
			return initsOf(ctx, cores, edits[i], w.objects, edits, sessions, once, others)
		}, nil
	}, func(string) {})
	if err == nil {
		for _, e := range edits {
			e.dropInit()
		}
	}
	if err != nil {
		return nil, err
	}
	return edits, nil
}

// outdated reports whether c was compiled against a package that tells its
// importers less now that its object is the one in objects. against does not
// cover that.
func (c *compiled) outdated(objects map[string]string) bool {
	for imp, was := range c.deps {
		if now := objects[imp]; now != was && weaker(was, now) {
			return true
		}
	}
	return false
}

// against sums up what a package is compiled against: the program's own
// packages it imports, as they are in apis, by import path.
func (r *runner) against(s *session, apis map[string]string) string {
	h := sha256.New()
	for _, imp := range s.imports {
		if api, ok := apis[imp]; ok {
			fmt.Fprintf(h, "%s %s\n", imp, api)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

// over reports whether there is no point in patching any more: the program
// ended, or a signal ends hgo.
func (r *runner) over() bool {
	select {
	case <-r.app.done:
		return true
	default:
		return len(r.sigs) > 0
	}
}

// savedSince returns the packages that were saved since r.seen, when w was
// compiled. A save that changes nothing, or that the compiler has read
// already, doesn't count. err is what compile returned.
func (r *runner) savedSince(w *work, err error) []string {
	r.lookAtEmbeds(r.poll)
	if w.embeds != nil || errors.Is(err, errNeedsRestart) {
		// The compiler may have read new contents of a file that the program is
		// told nothing about, or that are all there is to restart for.
		r.embeds.changedIn(slices.Collect(maps.Keys(w.done)))
	}
	cur := r.look()
	for d, c := range w.done {
		if !c.res.Unchanged() {
			r.seen[d] = "changed" // also if the file is as old as before
		}
	}
	return slices.DeleteFunc(r.differing(cur), func(d string) bool {
		c := w.done[d]
		if c == nil || !r.builder.Current(c.res) {
			return false
		}
		r.seen[d] = cur[d]
		return true
	})
}

// importPaths returns the import paths of the packages in dirs.
func (r *runner) importPaths(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		out = append(out, r.sessions[d].importPath)
	}
	return out
}

// sortedOnce returns the strings sorted, each once.
func sortedOnce(list []string) []string {
	return slices.Compact(slices.Sorted(slices.Values(list)))
}

// gone reports whether the program has ended, or does within wait. If it
// crashed, hgo starts it again: with the save that it was to be patched with.
func (r *runner) gone(wait time.Duration) bool {
	select {
	case <-r.exited():
	default:
		select {
		case <-r.exited():
		case <-time.After(wait):
			return false
		}
	}
	if r.crashed() {
		if err := r.start(); err != nil {
			r.failed(err)
		}
	}
	return true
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
			if r.gone(moment) { // and the agent with it
				return
			}
		}
		r.restartNow(why...)
	}
}

// discover finds the packages of the program's own that the pending ones
// import for the first time, and starts to watch them. The code in them is
// new to the program: it is loaded when a patch uses it. t0 is when hgo began
// to look. The error is a restartError if the program has to restart.
func (r *runner) discover(t0 time.Time) error {
	look := func(added bool) error {
		again := false
		// Importers first. What they import on disk tells whether the others
		// are in the program at all: a folder may be gone together with the
		// last import of it.
		for _, d := range slices.Backward(r.order()) {
			if !r.pending[d] || r.sessions[d].added != added {
				continue
			}
			own, err := r.builder.Own(d)
			if err == nil {
				r.add(own)
				// For order: what is on disk.
				r.sessions[d].imports, err = r.builder.Imports(d)
			}
			if err == nil {
				continue
			}
			again = r.setAside() || again
			if !r.pending[d] {
				continue
			}
			var deps *build.DepsChanged
			switch {
			case errors.As(err, &deps):
				return needsRestart("dependency changed: " + strings.Join(deps.Packages, ", "))
			case r.dev.changed() || r.dev.completed(d):
				// go get, for one: the program's build knows nothing of it.
				return needsRestart("go.mod changed")
			}
			// The mistake can be in a new one. Its files may have been saved
			// again since the compiler read them.
			own, patterns := r.imported(d)
			r.add(own)
			r.embeds.expect(patterns, t0)
			for dd := range own {
				if savedSince(dd, t0) {
					r.seen[dd] = ""
				}
			}
			return err
		}
		if r.setAside() || again {
			return errAgain
		}
		return nil
	}
	for {
		err := look(false)
		if err == nil {
			r.forgetUnused()
			err = look(true)
		}
		if err != errAgain {
			return err
		}
	}
}

// errAgain is for discover: there are more packages to look at.
var errAgain = errors.New("look again")

// used returns the directories of the packages that the program imports,
// directly or not, by what is on disk, and its own.
func (r *runner) used() map[string]bool {
	used, deps := map[string]bool{}, r.dependencies()
	var visit func(d string)
	visit = func(d string) {
		if used[d] {
			return
		}
		used[d] = true
		for _, dd := range deps[d] {
			visit(dd)
		}
	}
	visit(r.dir)
	return used
}

// forgetUnused drops the new packages that the program does not import after
// all.
func (r *runner) forgetUnused() {
	used := r.used()
	for d, s := range r.sessions {
		if !s.added || used[d] {
			continue
		}
		delete(r.sessions, d)
		delete(r.pending, d)
		delete(r.seen, d)
		r.embeds.drop(d)
		r.dirs = slices.DeleteFunc(r.dirs, func(dd string) bool { return dd == d })
	}
}

// setAside takes the packages that the program does not import any more out of
// the pending ones: they are not part of it, so there may be mistakes in them,
// or nothing left of them. It puts back those that it imports again, and
// reports whether there were any.
func (r *runner) setAside() (again bool) {
	used := r.used()
	for d, s := range r.sessions {
		switch {
		case s.added: // forgetUnused is for these
		case !used[d] && r.pending[d]:
			s.aside = true
			delete(r.pending, d)
		case used[d] && s.aside:
			s.aside, again = false, true
			r.pending[d] = true
		}
	}
	return again
}

// add starts to watch the packages in own that are new, to be compiled with
// the pending ones.
func (r *runner) add(own map[string]string) {
	for d, pkg := range own {
		if r.sessions[d] != nil || r.agent[pkg] {
			continue
		}
		r.added++
		r.sessions[d] = &session{pid: r.app.cmd.Process.Pid, instance: &r.app.instance, dir: d, builder: r.builder, importPath: pkg, added: true, interrupts: r.sigs, debugInfo: r.debugInfo, structs: r.flags.past(),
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
	show := func() {
		failed(err)
		if r.tests != nil {
			r.tests.unbuilt(err)
		}
	}
	if r.app != nil {
		// What ended the build may have ended the program too, as Ctrl-C does.
		select {
		case <-r.exited():
			show()
			return
		case sig := <-r.sigs:
			r.sigs <- sig
			return
		case <-time.After(moment):
		}
		show()
		idle("the old program goes on, waiting for the next save")
		return
	}
	show()
	idle("waiting for the next save")
	emit("waiting", noDetails{})
}

// order returns the program's package directories, each after the packages
// it imports.
func (r *runner) order() []string {
	var out []string
	deps := r.dependencies()
	seen := map[string]bool{}
	var visit func(d string)
	visit = func(d string) {
		if seen[d] {
			return
		}
		seen[d] = true
		for _, dd := range deps[d] {
			visit(dd)
		}
		out = append(out, d)
	}
	for _, d := range r.dirs {
		visit(d)
	}
	return out
}

// dependencies returns for each of the program's packages which others of them
// it imports, by directory.
func (r *runner) dependencies() map[string][]string {
	byPath := map[string]string{}
	for d, s := range r.sessions {
		if s.importPath != "" {
			byPath[s.importPath] = d
		}
	}
	out := map[string][]string{}
	for d, s := range r.sessions {
		for _, imp := range s.imports {
			if dd, ok := byPath[imp]; ok {
				out[d] = append(out[d], dd)
			}
		}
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

// affected returns the import paths of the packages in edits, and of those
// that import one, directly or not. If one is a main package, "main" is there
// too, since that is what its symbols have.
func (r *runner) affected(edits []edit) []string {
	seen, main := map[string]bool{}, false
	var add func(pkg, pkgPath string)
	add = func(pkg, pkgPath string) {
		main = main || pkgPath == "main"
		if pkg == "" || seen[pkg] {
			return
		}
		seen[pkg] = true
		for _, d := range r.importers(pkg) {
			add(r.sessions[d].importPath, r.sessions[d].pkgPath)
		}
	}
	for _, e := range edits {
		add(e.c.res.ImportPath, e.c.res.PkgPath)
	}
	if main {
		seen["main"] = true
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
	debugInfo       *debugInfo          // of app; nil without -debug, and if it doesn't work
	builds          int                 // so far, also those that failed
	dirs            []string            // the program's own packages, watched for edits
	sessions        map[string]*session // by package directory
	methods         methodSets          // changed since the program started
	signatures      signatures
	types           genericTypes
	pending         map[string]bool // changed packages not patched yet
	added           int             // how many packages add added
	agent           map[string]bool // the agent's packages, if the go command counts them as the program's
	watch           watcher
	poll            time.Duration // how often to look for changes
	embeds          embeds
	seen            map[string]string // the state of dirs that was built or patched last
	sigs            chan os.Signal
	hook            *hook // -on-patch; nil without it, and until the program first ran
	control         *control
	still           *stillLook // nil if there is none to come
	tests           *testRun   // hgo test; nil in hgo run
	toldEmbeds      bool       // what -live-embeds leaves as it was
}

// count is the number of the program's own packages.
func (r *runner) count() int {
	n := len(r.dirs)
	if r.tests != nil { // hgo made up the program, and maybe another
		n = len(slices.DeleteFunc(slices.Clone(r.dirs), func(d string) bool {
			_, err := os.Stat(d)
			return err != nil
		}))
	}
	return n
}

// shown is how messages name the package.
func (r *runner) shown() string {
	if r.tests != nil {
		return "the tests of " + relDir(r.tests.pkg.dir)
	}
	return relDir(r.dir)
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

	end func() bool // asks it to exit, and tells whether it did; nil in hgo run
}

// startProcess starts a program, which ends when hgo does. If crashes is set,
// hgo wants to know if it ends with one. prepare can change how it is started.
func startProcess(bin string, args []string, crashes bool, prepare ...func(*exec.Cmd)) (*process, error) {
	p := &process{cmd: exec.Command(bin, args...), done: make(chan struct{})}
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	p.cmd.Env = userEnv(p.cmd)
	if events != nil {
		p.cmd.Stdout = os.Stderr
	}
	if crashes {
		p.crashFile = newCrashFile()
	}
	for _, f := range prepare {
		f(p.cmd)
	}
	if err := p.cmd.Start(); err != nil {
		_ = os.Remove(p.crashFile)
		return nil, err
	}
	if err := bindToHgo(p.cmd.Process); err != nil {
		warn("%v", err)
	}
	go func() {
		p.err = p.cmd.Wait()
		release(p.cmd.Process.Pid)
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
	step("building %s", r.shown())
	emit("building", buildingEvent{relDir(r.dir), r.dir})
	r.builds++
	dir, pkg := build.PlaceOf(r.dir)
	args := slices.Concat([]string{"build", "-gcflags=all=" + r.flags.gcflags(), r.flags.ldflags() + r.debugInfoFlags()}, r.dev.Flags, r.flags.building(!r.built), []string{"-o", out, pkg})
	b := exec.Command(r.goBin, args...)
	b.Dir, b.Stdout, b.Stderr = dir, os.Stderr, os.Stderr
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
	r.forgetLook()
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
	info := r.prepareDebugInfo(out, own) // while the old program goes on

	if r.ended() && !r.crashed() {
		return errEnded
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
	r.debugInfo.remove()
	r.debugInfo = info
	var prepare []func(*exec.Cmd)
	if r.tests != nil {
		prepare = append(prepare, r.tests.attach)
	}
	if r.flags.structs {
		prepare = append(prepare, forStructFields)
	}
	app, err := startProcess(r.bin, r.args, r.outlives, prepare...)
	if err != nil {
		return err
	}
	if r.tests != nil {
		app.end = func() bool { return r.tests.endForRestart(r, app) }
	}
	started := false
	defer func() {
		if !started { // do not leave the program running if hgo gives up
			app.stop()
			r.embeds.begin() // what it wrote is not a save
		}
	}()

	err = r.baselines(own, app)
	if errors.As(err, new(interrupted)) {
		return err
	}
	if r.savedSource() {
		return errSaved // if there is an err, it can be for half of an edit
	}
	if err != nil {
		return err
	}
	r.debugInfoStarted(app)
	if err := r.waitForAgent(app); err != nil {
		return err
	}
	wrote := r.embeds.started() // first: what is saved after the next line counts
	if len(wrote) > 0 {
		r.baselinesWritten()
		if r.savedSource() {
			return errSaved
		}
	}
	started = true
	r.app, r.why, r.pending = app, nil, map[string]bool{}
	ready("watching %s · %s · pid %d", r.shown(), plural(r.count(), "package", "packages"), app.cmd.Process.Pid)
	emit("watching", watchingEvent{relDir(r.dir), r.dir, app.cmd.Process.Pid, len(r.dirs)})
	if len(wrote) > 0 {
		warn("changed while the program started, which does not count as a save: %s", few(wrote))
	}
	r.control.started(app.cmd.Process.Pid)
	r.live(change{restarted: true, pid: app.cmd.Process.Pid})
	return nil
}

// watchDirs makes own the packages to watch. r.seen gets the state that the
// build at t0 started from; for a package that was not watched yet, that is
// its state now unless a file in it was saved since.
func (r *runner) watchDirs(own map[string]string, t0 time.Time) {
	r.dirs = slices.Sorted(maps.Keys(own))
	now := r.look()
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
func (r *runner) savedSource() bool { return !maps.Equal(r.look(), r.seen) }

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
	dir, pkg := build.PlaceOf(dir)
	out, err := goOutput(r.goBin, dir, r.dev.Env, append(append([]string{"list", "-e", "-deps"}, r.dev.Flags...),
		"-json=ImportPath,Dir,Module,EmbedPatterns,Error", pkg)...) // Error for build.Run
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
		r.sessions[d] = &session{pid: app.cmd.Process.Pid, instance: &app.instance, dir: d, builder: r.builder, importPath: own[d], imports: imports, interrupts: r.sigs, structs: r.flags.past(),
			base: filepath.Join(r.tmp, fmt.Sprintf("base-%d.o", i))}
	}
	overrides := map[string]string{}
	err = inOrder(context.Background(), r.builder.Flags.Jobs(), r.order(), r.dependencies(), nil, func(d string) (task, error) {
		if len(r.sigs) > 0 {
			return nil, interrupted{<-r.sigs}
		}
		s, objects := r.sessions[d], maps.Clone(overrides)
		return func(ctx context.Context, _ int) error { return s.baseline(ctx, out, objects) }, nil
	}, func(d string) {
		if s := r.sessions[d]; !s.cgo {
			overrides[s.importPath] = s.base
		}
	})
	if err == nil {
		r.types = r.genericTypes(nil)
	}
	return err
}

// baselinesWritten compiles the packages again that embed files which the
// program changed while it started. Their baselines have the old contents or the
// new ones, whichever came first, and the next patch gets the new ones: what is
// not a save must not look like a change then. A package that does not compile
// any more, without a file, keeps its baseline.
func (r *runner) baselinesWritten() {
	out, err := os.MkdirTemp(r.tmp, "base-")
	if err != nil {
		return
	}
	if !r.flags.on("work") {
		defer os.RemoveAll(out)
	}
	objects := map[string]string{}
	for _, s := range r.sessions {
		if !s.cgo {
			objects[s.importPath] = s.base
		}
	}
	for dir, p := range r.embeds.pkgs {
		if s := r.sessions[dir]; p.wrote && s != nil && !s.cgo {
			s.embedAgain(out, objects)
		}
	}
}

// stop handles a signal for hgo: the program gets it too and hgo waits for
// it to exit. A second signal, or 5 seconds, kills it.
func (r *runner) stop(sig os.Signal) error {
	if r.tests != nil {
		return r.tests.stop(r, sig)
	}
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
	if p.end != nil && p.end() {
		p.cleanup()
		return
	}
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
// On Windows a virus scanner, say, may have one of them open for a moment.
func install(from, to string) error {
	for t0 := time.Now(); ; time.Sleep(10 * time.Millisecond) {
		if err := tryInstall(from, to); !build.InUse(err) || time.Since(t0) > 5*time.Second {
			return err
		}
	}
}

func tryInstall(from, to string) error {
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
	listens := func() bool {
		fi, err := os.Lstat(proto.SocketPath(pid)) // Lstat: Windows can't Stat a socket
		if err == nil {
			p.socket = fi
		}
		return err == nil
	}
	for {
		if listens() {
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
			if listens() { // it started and ended since the last look
				return nil
			}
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
