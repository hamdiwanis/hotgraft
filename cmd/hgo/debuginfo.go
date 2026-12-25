package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/debuginfo"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// debugInfo tells debuggers about patched code, for hgo run -debug on Linux.
// It is nil otherwise. A patch doesn't depend on it: if something fails here,
// a debugger doesn't see the new code, and hgo says so.
type debugInfo struct {
	program *debuginfo.Program // nil after giveUp
	dir     string             // with its files
	app     *process
	sigs    chan os.Signal
	pending bool     // the debugger's files are not up to date
	left    []string // functions patched since the last update that have breakpoints in the old code
	over    bool     // app is not the program any more that this is about
}

// debugInfoFile is the file with the debug information of the program's own
// packages. Its name is in the program: were it the same for each build, the go
// command would leave a program alone that has not changed since the last one,
// and prepareDebugInfo needs it as the linker wrote it.
func (r *runner) debugInfoFile() string {
	return filepath.Join(r.tmp, fmt.Sprintf("debug-%d", r.builds), "program")
}

// debugInfoWanted reports whether debuggers are to see patched code, or with an
// error, why they can't.
func (r *runner) debugInfoWanted() (bool, error) {
	switch {
	case !r.flags.debug || runtime.GOOS != "linux":
		return false, nil
	case r.flags.values["o"] != "":
		return false, errors.New("hgo has to change the program's file for that, and leaves yours alone; run it without -o")
	case strings.ContainsAny(r.tmp, `'"`): // the linker's flags can't have both
		return false, fmt.Errorf("the folder %s has a quote in its name", r.tmp)
	}
	return true, nil
}

// debugInfoFlags are the linker flags for it.
func (r *runner) debugInfoFlags() string {
	if want, _ := r.debugInfoWanted(); !want {
		return ""
	}
	file := r.debugInfoFile()
	return " -compressdwarf=false '-X=" + agentPkg + ".debugInfo=" + file + "'"
}

// prepareDebugInfo changes what the program that was just built, bin, says about
// its own packages, given as in runner.watchDirs, so that patches can be added.
func (r *runner) prepareDebugInfo(bin string, own map[string]string) *debugInfo {
	if want, err := r.debugInfoWanted(); err != nil {
		notSeen(err)
		return nil
	} else if !want {
		return nil
	}
	var pkgs []string
	for dir, pkg := range own {
		if dir == r.dir {
			pkg = "main"
		}
		pkgs = append(pkgs, pkg)
	}
	t0 := time.Now()
	file := r.debugInfoFile()
	d := &debugInfo{dir: filepath.Dir(file), sigs: r.sigs}
	err := os.Mkdir(d.dir, 0o700)
	if err == nil {
		err = caught(func() (err error) { // it changes the program last
			d.program, err = debuginfo.New(bin, d.dir, file, pkgs, agentPkg+".debugDynamic")
			return err
		})
	}
	if err != nil {
		d.remove()
		notSeen(err)
		return nil
	}
	details("debug information: %s", ms(time.Since(t0)))
	return d
}

// remove removes the files, once nothing runs that has them on its list.
func (d *debugInfo) remove() {
	if d != nil {
		_ = os.RemoveAll(d.dir)
	}
}

// caught calls f, and makes an error of a panic. Package debuginfo reads what
// the compiler and the linker wrote for themselves, also those of a Go release
// that nobody has seen yet. No patch depends on it, and a panic would end the
// program with hgo.
func caught(f func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			if verbose {
				os.Stderr.Write(debug.Stack())
			}
			err = &mistakeError{p}
		}
	}()
	return f()
}

type mistakeError struct{ value any }

func (e *mistakeError) Error() string { return fmt.Sprintf("a mistake in hgo: %v", e.value) }

// try calls f, which uses d.program. After a panic it can't be used any more.
func (d *debugInfo) try(f func() error) error {
	err := caught(f)
	var m *mistakeError
	if errors.As(err, &m) {
		d.giveUp(err)
	}
	return err
}

// giveUp makes the next update hide the program's own packages from debuggers:
// what is known about them now would be wrong after a patch.
func (d *debugInfo) giveUp(err error) {
	d.program, d.pending = nil, true
	warn("a debugger won't see patched code until the program restarts, nor your other packages if it attaches from now on: %v", err)
}

// works reports whether there is anything to tell a debugger.
func (d *debugInfo) works() bool { return d != nil && d.program != nil }

// notSeen says that debuggers don't know the patched code.
func notSeen(err error) { warn("a debugger won't see patched code: %v", err) }

// debugInfoStarted notes the objects of the program that now runs as app.
func (r *runner) debugInfoStarted(app *process) {
	d := r.debugInfo
	if d == nil {
		return
	}
	d.app = app
	builder := r.builder // of this program: r has that of the next one while that is built
	d.program.Archive = func(pkg string) string { return builder.Archives()[pkg] }
	objects := map[string]string{}
	for _, s := range r.sessions {
		if !s.cgo {
			objects[s.pkgPath] = s.base
		}
		s.debugInfo = d
	}
	if err := d.try(func() error { return d.program.Started(r.bin, objects) }); err != nil && d.works() {
		d.giveUp(err)
	}
}

// patched notes what the agent did for req.
func (d *debugInfo) patched(req proto.Request, resp *proto.Response) {
	if !d.works() || resp.Loaded == nil && !resp.OK {
		return
	}
	d.pending = true
	if err := d.try(func() error { return d.program.Patched(req, resp) }); err != nil && d.works() {
		notSeen(err)
	}
	if resp.Loaded != nil {
		d.left = append(d.left, resp.Loaded.Breakpoints...)
	}
}

// changed notes that object has the code of pkg that now runs.
func (d *debugInfo) changed(pkg, object string) {
	if d.works() {
		d.pending = true
		_ = d.try(func() error { d.program.Changed(pkg, object); return nil })
	}
}

// updateDebugInfo is debugInfo.update for the program that runs. If hgo waits
// to restart it, it also gets what is still missing, but not if a debugger
// could hold it: the restart must not wait for that.
func (r *runner) updateDebugInfo() {
	if d := r.debugInfo; d != nil && r.app != nil && d.app == r.app && (r.why == nil || !debugged(r.app.cmd.Process.Pid)) {
		d.update()
	}
}

// update gives the agent the files for what changed. A debugger that is
// attached keeps the files it has read, so it gets additions only. Once it is
// gone, update puts right what that left behind.
func (d *debugInfo) update() {
	switch {
	case d.over:
		return
	case !d.works():
		d.hide()
		return
	}
	pid := d.app.cmd.Process.Pid
	attached := (d.pending || d.program.Stale()) && debugged(pid)
	if !d.pending && (attached || !d.program.Stale()) {
		return
	}
	left := sortedOnce(d.left)
	d.pending, d.left = false, nil
	t0 := time.Now()
	var view *debuginfo.View
	get := func(f func() (*debuginfo.View, error)) error {
		return d.try(func() (err error) {
			view, err = f()
			return err
		})
	}
	var err error
	if !attached {
		if err = get(d.program.All); err != nil && d.works() {
			notSeen(err)
			err = get(d.program.Hidden)
		}
		if err == nil {
			attached, err = d.send(view)
		}
	}
	if attached && err == nil {
		if err = get(d.program.New); err == nil && len(view.Files) == 0 {
			err = d.try(func() error { view.Published(); return nil }) // there is nothing to send
		} else if err == nil {
			_, err = d.send(view)
		}
	}
	var in interrupted
	switch {
	case !d.works():
		d.hide()
	case errors.As(err, &in):
		d.sigs <- in.sig // the main loop ends hgo
	case err != nil:
		if !d.gone() {
			notSeen(err)
		}
	default:
		if verbose {
			detail("debug information: " + plural(len(view.Files), "file", "files") + ", " + ms(time.Since(t0)))
		}
		if len(left) > 0 && attached {
			detail("breakpoints in the old code of " + names(left) + ": remove them and set them again")
		}
		if len(view.Behind) > 0 {
			warn("the debugger has old lines for %s: attach it again", names(view.Behind))
		}
		if len(view.Constants) > 0 {
			warn("the debugger has the old value of %s: attach it again", names(view.Constants))
		}
		if len(view.Moved) > 0 {
			detail("lines moved in " + strings.Join(view.Moved, ", ") + ": attach the debugger again before you set breakpoints there by line")
		}
	}
}

// send gives a view to the agent. again is set if a debugger attached just
// now, and the view was not for that.
func (d *debugInfo) send(view *debuginfo.View) (again bool, err error) {
	resp, err := d.ask(&view.View)
	done := view.Dropped
	switch {
	case err == nil && resp.OK:
		done = view.Published
		if resp.Debugged {
			err = errors.New("it attached during a patch: attach it again")
		}
	case err == nil && resp.Debugged:
		again = true
	case err == nil:
		err = &agentError{resp.Error}
	}
	if mistake := d.try(func() error { done(); return nil }); mistake != nil {
		err = mistake
	}
	return again, err
}

// ask sends a view. Not to another program with the same process id, which has
// other code at the same addresses: see proto.Request.Instance.
func (d *debugInfo) ask(view *proto.View) (*proto.Response, error) {
	return send(d.app.cmd.Process.Pid, proto.Request{View: view, Instance: d.app.instance}, d.sigs)
}

// hide empties the agent's list, for debuggers that attach later. The program's
// file says nothing about its own packages: see debuginfo.New. A debugger that
// is attached keeps what it has read, so this waits until it is gone.
func (d *debugInfo) hide() {
	if !d.pending || debugged(d.app.cmd.Process.Pid) {
		return
	}
	resp, err := d.ask(&proto.View{Replace: true})
	var in interrupted
	switch {
	case errors.As(err, &in):
		d.sigs <- in.sig
	case err == nil && resp.Debugged:
		// It attached just now.
	case err == nil && resp.OK:
		d.pending = false
	case !d.gone():
		d.pending = false
		if err == nil {
			err = &agentError{resp.Error}
		}
		warn("a debugger may show old code of your packages: %v", err)
	}
}

// gone reports whether the program ended or replaced itself (exec), so that it
// didn't take a view. The main loop sees to that.
func (d *debugInfo) gone() bool {
	pid := d.app.cmd.Process.Pid
	for end := time.Now().Add(instanceTimeout); time.Now().Before(end) && !debugged(pid); time.Sleep(50 * time.Millisecond) {
		select {
		case <-d.app.done:
			d.over = true
			return true
		default:
		}
		if now, err := instanceOf(pid, nil); err == nil {
			d.over = d.app.instance != "" && now != d.app.instance
			return d.over
		}
	}
	return false
}
