package main

import (
	"errors"
	"flag"
	"fmt"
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
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// devFlags are required for patching: no inlining, runtime linknames, and the
// symbol table (-s=false, after the user's -ldflags, wins over their -s).
var devFlags = []string{"-gcflags=all=-l", "-ldflags=-checklinkname=0"}

func runCmd(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	goBin := fs.String("go", "go", "go command used to build and patch")
	poll := fs.Duration("poll", 20*time.Millisecond, "how often to check files for changes")
	tags := fs.String("tags", "", "build tags, as for go build")
	ldflags := fs.String("ldflags", "", "linker flags, as for go build (e.g. -X main.version=dev)")
	race := fs.Bool("race", false, "not supported: race-instrumented code cannot be patched")
	fs.BoolVar(&verbose, "v", verbose, "print timings, loaded packages and code pool use")
	_ = fs.Parse(args)
	if *race {
		return errors.New("-race is not supported: patches would not be race-instrumented; use go run -race for race testing")
	}
	if *poll <= 0 {
		return fmt.Errorf("-poll must be positive, not %v", *poll)
	}
	if fs.NArg() < 1 {
		usage()
	}
	dir, err := packageDir(*goBin, fs.Arg(0), *tags)
	if err != nil {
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
	defer os.RemoveAll(tmp)
	r := &runner{goBin: *goBin, dir: dir, args: fs.Args()[1:], opts: devOptions{Tags: *tags}, ldflags: *ldflags,
		tmp: tmp, bin: filepath.Join(tmp, "bin", filepath.Base(dir)+exeSuffix())}
	// Catch signals before starting the program: a program started while
	// hgo still ignores SIGINT (as a background job of a script does) would
	// inherit that and ignore Ctrl-C too.
	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	if err := r.start(); err != nil {
		return err
	}

	last := snapshots(r.dirs)
	tick := time.NewTicker(*poll)
	defer tick.Stop()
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
			return r.app.exitError()
		case sig := <-sigs:
			return r.stop(sig, sigs)
		case <-tick.C:
		}
		cur := snapshots(r.dirs)
		if maps.Equal(cur, last) {
			continue
		}
		// Wait until the files stop changing: an editor (or a script) that
		// truncates and then writes would otherwise be seen mid-save.
		for {
			time.Sleep(*poll)
			next := snapshots(r.dirs)
			if maps.Equal(next, cur) {
				break
			}
			cur = next
		}
		var changed []string
		for _, d := range r.dirs {
			if cur[d] != last[d] {
				changed = append(changed, d)
			}
		}
		last = cur
		if r.app == nil {
			// The last build failed: try again with this save.
			if err := r.start(); err != nil {
				failed(err)
				idle("waiting for the next save")
			}
		} else {
			r.patch(changed)
		}
		// Compare the next round against what was just patched, not against
		// the files now: a save made while patching must not be lost. A
		// restart may have added packages; those start from their files now.
		for d, snap := range snapshots(r.dirs) {
			if _, ok := last[d]; !ok {
				last[d] = snap
			}
		}
	}
}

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
// patched. Nothing is patched unless every package compiles; packages that
// did not compile are tried again with the next save.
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
	defer os.RemoveAll(out)

	// Compile dependencies first, against the code now running: the archives
	// go list reported may predate the program's own packages' last changes.
	overrides := map[string]string{}
	for _, s := range r.sessions {
		if !s.cgo && s.importPath != "" {
			overrides[s.importPath] = s.base
		}
	}
	todo := maps.Clone(r.pending)
	var all []*compiled
	for _, d := range r.order() {
		if !todo[d] {
			continue
		}
		s := r.sessions[d]
		if s.cgo {
			r.restartNow(path.Base(s.importPath) + " uses cgo, which cannot be patched")
			return
		}
		c, err := s.compile(out, overrides)
		if err != nil {
			failed(err)
			return // keep r.pending: try again with the next save
		}
		overrides[c.res.ImportPath] = c.res.Object
		if c.api != s.api {
			// Importers compiled the old constants, types or generic code.
			for _, dd := range r.importers(s.importPath) {
				todo[dd] = true
			}
		}
		all = append(all, c)
	}

	type patch struct {
		c     *compiled
		funcs []string
	}
	var patches []patch
	for _, c := range all {
		funcs, err := c.s.check(c)
		switch {
		case errors.Is(err, errNeedsRestart):
			r.restartNow(reasons(err)...)
			return
		case errors.Is(err, errNoChange):
			patches = append(patches, patch{c, nil})
		case err != nil:
			failed(err)
			return
		default:
			patches = append(patches, patch{c, funcs})
		}
	}
	var patched []string
	for _, p := range patches {
		if p.funcs == nil {
			if err := p.c.s.accept(p.c); err != nil {
				failed(err)
				return
			}
			continue
		}
		if err := p.c.s.apply(p.c, p.funcs); err != nil {
			why := reasons(err)
			if why == nil {
				why = []string{err.Error()}
			}
			// Earlier packages of this save may be patched already: a fresh
			// start is the only consistent state.
			r.restartNow(why...)
			return
		}
		patched = append(patched, p.funcs...)
	}
	clear(r.pending)
	if len(patched) == 0 {
		idle("saved, no function bodies changed")
	} else {
		done("patched %s · %s", names(patched), ms(time.Since(t0)))
	}
}

// failed reports an error; compiler output goes under it.
func failed(err error) {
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
func (r *runner) restartNow(why ...string) {
	restarting("restarting (state is lost)")
	for _, w := range why {
		detail(w)
	}
	if err := r.restart(); err != nil {
		failed(err)
		idle("waiting for the next save")
	}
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
	dirs            []string            // the program's own packages, watched for edits
	sessions        map[string]*session // by package directory
	pending         map[string]bool     // changed packages not patched yet
}

// process is a running program.
type process struct {
	cmd  *exec.Cmd
	done chan struct{} // closed when the program has exited
	err  error         // its exit status, once done is closed
}

func startProcess(bin string, args []string) (*process, error) {
	p := &process{cmd: exec.Command(bin, args...), done: make(chan struct{})}
	p.cmd.Stdin, p.cmd.Stdout, p.cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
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
	<-p.done
	p.cleanup()
}

// cleanup removes what the program's agent leaves behind when it is killed.
func (p *process) cleanup() {
	_ = os.Remove(proto.SocketPath(p.cmd.Process.Pid))
}

// exitError turns the program's exit status into hgo's: the same exit code,
// with no message.
func (p *process) exitError() error {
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

// exitCode makes hgo exit with that code and no message.
type exitCode int

func (e exitCode) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

func (r *runner) build() error {
	step("building %s", relDir(r.dir))
	flags := slices.Clone(devFlags)
	for i, f := range flags {
		if strings.HasPrefix(f, "-ldflags=") {
			if r.ldflags != "" {
				f += " " + r.ldflags
			}
			flags[i] = f + " -s=false"
		}
	}
	args := append(append(append([]string{"build"}, flags...), r.dev.Flags...), "-o", r.bin, ".")
	b := exec.Command(r.goBin, args...)
	b.Dir, b.Stdout, b.Stderr = r.dir, os.Stderr, os.Stderr
	b.Env = append(os.Environ(), r.dev.Env...)
	if err := b.Run(); err != nil {
		return fmt.Errorf("build failed: %w", err)
	}
	return nil
}

// start builds and starts the program, records the baseline objects and
// waits for the agent.
func (r *runner) start() error {
	r.app = nil
	// Again on every start: go.mod may have changed.
	dev, err := prepareDevBuild(r.goBin, r.dir, r.opts)
	if err != nil {
		return err
	}
	r.dev = dev
	if err := r.build(); err != nil {
		return err
	}
	if r.builder == nil {
		r.builder = &build.Builder{Go: r.goBin, ListFlags: r.dev.Flags, Env: r.dev.Env}
	}
	paths, err := importPaths(r.goBin, r.dir, r.dev.Flags, r.dev.Env)
	if err != nil {
		return err
	}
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
			app.kill()
		}
	}()

	if err := r.baselines(paths, app.cmd.Process.Pid); err != nil {
		return err
	}
	if err := waitForAgent(app); err != nil {
		return err
	}
	started = true
	r.app, r.pending = app, map[string]bool{}
	ready("watching %s · %s · pid %d", relDir(r.dir), plural(len(r.dirs), "package", "packages"), app.cmd.Process.Pid)
	return nil
}

// baselines compiles every package of the program as it was built, each
// after the packages it imports, so all are compiled against the same code.
func (r *runner) baselines(paths map[string]string, pid int) error {
	dirs := slices.Sorted(maps.Keys(paths))
	out, err := os.MkdirTemp(r.tmp, "base-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(out)
	r.cleanup()
	r.dirs = dirs
	r.sessions = map[string]*session{}
	for i, d := range dirs {
		s := &session{pid: pid, dir: d, builder: r.builder, base: filepath.Join(r.tmp, fmt.Sprintf("base-%d.o", i))}
		s.importPath = paths[d]
		if imports, err := build.ParseImports(d); err == nil {
			s.imports = imports
		}
		r.sessions[d] = s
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
func (r *runner) stop(sig os.Signal, sigs <-chan os.Signal) error {
	if r.app == nil {
		return exitCode(130)
	}
	// Ctrl-C in a terminal reaches every process in the foreground group,
	// the program included: passing it on would deliver it twice.
	if sig != os.Interrupt || !interruptReachesChild() {
		if err := r.app.cmd.Process.Signal(sig); err != nil {
			_ = r.app.cmd.Process.Kill() // Windows can't send signals
		}
	}
	select {
	case <-r.app.done:
	case <-sigs:
		r.app.kill()
	case <-time.After(5 * time.Second):
		warn("program did not exit, killing it")
		r.app.kill()
	}
	r.app.cleanup()
	return r.app.exitError()
}

// restart stops the program and starts a fresh build of it.
func (r *runner) restart() error {
	app := r.app
	r.app = nil
	if app != nil {
		if err := app.cmd.Process.Signal(syscall.SIGTERM); err != nil {
			_ = app.cmd.Process.Kill() // Windows can't send SIGTERM
		}
		select {
		case <-app.done:
		case <-time.After(3 * time.Second):
			_ = app.cmd.Process.Kill()
			<-app.done
		}
		app.cleanup()
	}
	return r.start()
}

func (r *runner) cleanup() {
	for _, s := range r.sessions {
		os.Remove(s.base)
	}
}

// importPaths returns the packages the program is built from that belong to
// its own module, the code a developer edits, as a map from directory to
// import path. hotgraft's agent and what it imports are left out.
func importPaths(goBin, dir string, flags, env []string) (map[string]string, error) {
	list := func(args ...string) ([]string, error) {
		c := exec.Command(goBin, append(append([]string{"list"}, flags...), args...)...)
		c.Env = append(os.Environ(), env...)
		c.Dir, c.Stderr = dir, os.Stderr
		out, err := c.Output()
		if err != nil {
			return nil, fmt.Errorf("go list: %w", err)
		}
		return strings.Fields(string(out)), nil
	}
	own, err := list("-deps", "-f", "{{if and .Module .Module.Main}}{{.ImportPath}}={{.Dir}}{{end}}", ".")
	if err != nil {
		return nil, err
	}
	skip := map[string]bool{}
	if agent, err := list("-deps", agentPkg); err == nil {
		for _, p := range agent {
			skip[p] = true
		}
	}
	paths := map[string]string{}
	for _, l := range own {
		if pkg, d, ok := strings.Cut(l, "="); ok && !skip[pkg] {
			paths[d] = pkg
		}
	}
	return paths, nil
}

const agentPkg = "github.com/hamdiwanis/hotgraft/agent"

// snapshots summarizes, per directory, the names, sizes and modification
// times of its .go files; any save changes it.
func snapshots(dirs []string) map[string]string {
	out := make(map[string]string, len(dirs))
	for _, dir := range dirs {
		ents, _ := os.ReadDir(dir)
		var sb strings.Builder
		for _, e := range ents {
			if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
				continue
			}
			if fi, err := e.Info(); err == nil {
				fmt.Fprintf(&sb, "%s:%d:%d;", e.Name(), fi.Size(), fi.ModTime().UnixNano())
			}
		}
		out[dir] = sb.String()
	}
	return out
}

func waitForAgent(p *process) error {
	path := proto.SocketPath(p.cmd.Process.Pid)
	for i := 0; i < 200; i++ {
		if _, err := os.Lstat(path); err == nil { // Lstat: Windows can't Stat a socket
			return nil
		}
		select {
		case <-p.done:
			p.cleanup()
			if err := p.exitError(); err != nil {
				return fmt.Errorf("program exited before the agent started (%w)", err)
			}
			return fmt.Errorf("program exited before the agent started (%w)", exitCode(0))
		case <-time.After(25 * time.Millisecond):
		}
	}
	return fmt.Errorf("no agent socket at %s: does the program import github.com/hamdiwanis/hotgraft/agent?", path)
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
