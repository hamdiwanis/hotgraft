package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// devOverlay is the user's -overlay file as it was when the program was built.
// The go command takes one -overlay only, so hgo adds its own to a copy.
type devOverlay struct {
	file  string // "" without -overlay
	ours  bool   // hgo test made it, and changes it itself
	stamp string
	files *build.Overlay
}

// read reads the file, if there is one, and makes build.FS show the files as
// the go command will see them.
func (o *devOverlay) read() (err error) {
	if o.file == "" {
		return nil
	}
	o.stamp = build.Stamp([]string{o.file})
	if o.files, err = build.ReadOverlay(o.file); err != nil {
		return err
	}
	build.SetOverlay(o.files)
	return nil
}

// changed reports whether the file was edited since. The files it names are
// watched in the place of those that they replace.
func (o devOverlay) changed() bool {
	return o.file != "" && !o.ours && build.Stamp([]string{o.file}) != o.stamp
}

// why is the reason to restart once changed.
func (o devOverlay) why() string { return "overlay changed: " + relDir(o.file) }

// writeOverlay writes a file for go build -overlay.
func writeOverlay(file string, replace map[string]string) error {
	data, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		return err
	}
	return os.WriteFile(file, data, 0o600)
}

// look returns the state of the program's packages on disk.
func (r *runner) look() map[string]string {
	if r.tests != nil {
		err := r.tests.pkg.refresh(r)
		if err != nil && fmt.Sprint(err) != fmt.Sprint(r.tests.lookErr) {
			warn("%v", err)
		}
		r.tests.lookErr = err
	}
	return r.watch.snapshot(r.dirs)
}

// readOverlay reads the user's -overlay file for a new build, and sets r.seen
// to what the watcher sees with it: with another overlay, folders have other
// files.
func (r *runner) readOverlay(o *devOverlay) error {
	if r.tests != nil {
		*o = devOverlay{file: r.tests.pkg.file, ours: true}
	}
	r.seen = r.look() // hgo test may change the overlay here
	err := o.read()
	if o.file == "" || o.ours {
		return err
	}
	r.watch = watcher{file: o.file}
	r.seen = r.watch.snapshot(r.dirs)
	r.seen[o.file] = o.stamp // not that of a save after read
	return err
}
