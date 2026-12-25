package build

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
)

// An Overlay is what the user's -overlay flag puts in the place of files: the
// go command builds the program as if they were there. hgo has to see the
// same files, to notice saves and to compile patches. A nil Overlay is what
// is on disk.
type Overlay struct {
	replace map[string]string // by absolute path; "" for a file that is taken away
	dirs    map[string]bool   // folders that have to be there for the files
}

// FS is the source tree as the go command sees it. It stands for the files on
// disk until SetOverlay.
var FS overlayFS

type overlayFS struct{ now atomic.Pointer[Overlay] }

// SetOverlay makes FS show the files of o.
func SetOverlay(o *Overlay) { FS.now.Store(o) }

// ReadOverlay reads a file in the format of go build -overlay. Paths in it are
// relative to the working directory, as they are for the go command.
func ReadOverlay(file string) (*Overlay, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, fmt.Errorf("-overlay: %w", err)
	}
	var cfg struct{ Replace map[string]string }
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("-overlay: %s: %w", file, err)
	}
	replace := map[string]string{}
	for from, to := range cfg.Replace {
		if from == "" {
			return nil, fmt.Errorf("-overlay: %s: empty path in Replace", file)
		}
		if from, err = filepath.Abs(from); err != nil {
			return nil, err
		}
		if to != "" {
			if to, err = filepath.Abs(to); err != nil {
				return nil, err
			}
		}
		replace[from] = to
	}
	return NewOverlay(replace), nil
}

// NewOverlay returns an overlay that puts files in the place of others. All
// paths are absolute; "" takes a file away.
func NewOverlay(replace map[string]string) *Overlay {
	o := &Overlay{replace: replace, dirs: map[string]bool{}}
	for from, to := range replace {
		if to == "" {
			continue
		}
		for d := filepath.Dir(from); !o.dirs[d]; d = filepath.Dir(d) {
			o.dirs[d] = true
		}
	}
	return o
}

// Replace returns what the overlay replaces, by absolute path, as in the
// file.
func (o *Overlay) Replace() map[string]string {
	if o == nil {
		return map[string]string{}
	}
	return maps.Clone(o.replace)
}

// Actual returns the path of the file whose contents path has: path itself for
// one that is not replaced, or that the overlay takes away.
func (v *overlayFS) Actual(path string) string {
	if to, how := v.find(path); how == replaced {
		return to
	}
	return path
}

// How an overlay treats a path.
const (
	asOnDisk = iota
	replaced
	gone
	folder // it has to be there for a file that replaces something
)

func (v *overlayFS) find(path string) (to string, how int) {
	o := v.now.Load()
	if o == nil || len(o.replace) == 0 {
		return "", asOnDisk
	}
	path = filepath.Clean(path)
	if to, ok := o.replace[path]; ok && to != "" {
		return to, replaced
	} else if ok {
		return "", gone
	}
	if o.dirs[path] {
		return "", folder
	}
	// Nothing is left below a folder that is replaced by a file.
	for d := filepath.Dir(path); ; d = filepath.Dir(d) {
		if _, ok := o.replace[d]; ok {
			return "", gone
		}
		if d == filepath.Dir(d) {
			return "", asOnDisk
		}
	}
}

// Stat is os.Stat.
func (v *overlayFS) Stat(path string) (os.FileInfo, error) { return v.stat(path, os.Stat) }

// Lstat is os.Lstat.
func (v *overlayFS) Lstat(path string) (os.FileInfo, error) { return v.stat(path, os.Lstat) }

func (v *overlayFS) stat(path string, stat func(string) (os.FileInfo, error)) (os.FileInfo, error) {
	to, how := v.find(path)
	switch how {
	case gone:
		return nil, &fs.PathError{Op: "stat", Path: path, Err: fs.ErrNotExist}
	case replaced:
		fi, err := os.Stat(to)
		if err != nil {
			return nil, err
		}
		return namedInfo{fi, filepath.Base(path)}, nil
	}
	fi, err := stat(path)
	if how == folder && errors.Is(err, fs.ErrNotExist) {
		return folderInfo(filepath.Base(path)), nil
	}
	return fi, err
}

// ReadFile is os.ReadFile.
func (v *overlayFS) ReadFile(path string) ([]byte, error) {
	to, how := v.find(path)
	switch how {
	case gone:
		return nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrNotExist}
	case replaced:
		path = to
	}
	return ReadFile(path)
}

// ReadFile is os.ReadFile for a file that may be in the middle of a save.
func ReadFile(path string) ([]byte, error) { return whenFree(os.ReadFile, path) }

// Open is os.Open, likewise.
func Open(path string) (*os.File, error) { return whenFree(os.Open, path) }

// whenFree calls open, on Windows also a few times: there a file can't be
// opened for the moment in which an editor replaces it, or a virus scanner
// reads it.
func whenFree[T any](open func(string) (T, error), path string) (T, error) {
	for t0 := time.Now(); ; time.Sleep(5 * time.Millisecond) {
		f, err := open(path)
		if !InUse(err) || time.Since(t0) > time.Second {
			return f, err
		}
	}
}

// What Windows says if someone else has a file open.
const sharingViolation, accessDenied = syscall.Errno(32), syscall.Errno(5)

// InUse reports whether err can be there because someone else has the file
// open, as Windows says it.
func InUse(err error) bool {
	return runtime.GOOS == "windows" && (errors.Is(err, sharingViolation) || errors.Is(err, accessDenied))
}

// saysInUse is InUse for what a program written in Go printed.
func saysInUse(output string) bool {
	return runtime.GOOS == "windows" && (strings.Contains(output, sharingViolation.Error()) || strings.Contains(output, accessDenied.Error()))
}

// ReadDir is os.ReadDir.
func (v *overlayFS) ReadDir(dir string) ([]os.DirEntry, error) {
	_, how := v.find(dir)
	if how == gone || how == replaced {
		return nil, &fs.PathError{Op: "open", Path: dir, Err: fs.ErrNotExist}
	}
	ents, err := os.ReadDir(dir)
	o := v.now.Load()
	if o == nil || len(o.replace) == 0 || err != nil && !(how == folder && errors.Is(err, fs.ErrNotExist)) {
		return ents, err
	}
	dir = filepath.Clean(dir)
	extra := map[string]os.DirEntry{}
	for from, to := range o.replace {
		if filepath.Dir(from) != dir || from == dir {
			continue
		}
		extra[filepath.Base(from)] = nil
		if to == "" {
			continue
		}
		if fi, err := v.Stat(from); err == nil {
			extra[filepath.Base(from)] = fs.FileInfoToDirEntry(fi)
		}
	}
	for d := range o.dirs {
		if filepath.Dir(d) != dir || d == dir || slices.ContainsFunc(ents, func(e os.DirEntry) bool { return e.Name() == filepath.Base(d) }) {
			continue
		}
		extra[filepath.Base(d)] = fs.FileInfoToDirEntry(folderInfo(filepath.Base(d)))
	}
	ents = slices.DeleteFunc(ents, func(e os.DirEntry) bool { _, ok := extra[e.Name()]; return ok })
	for _, e := range extra {
		if e != nil {
			ents = append(ents, e)
		}
	}
	slices.SortFunc(ents, func(a, b os.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return ents, nil
}

// Dir returns the tree below dir, for the functions of package io/fs.
func (v *overlayFS) Dir(dir string) fs.FS { return dirFS{v, dir} }

type dirFS struct {
	v   *overlayFS
	dir string
}

func (d dirFS) file(name string) string { return filepath.Join(d.dir, filepath.FromSlash(name)) }

func (d dirFS) Open(name string) (fs.File, error) {
	if to, how := d.v.find(d.file(name)); how == gone {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	} else if how == replaced {
		return os.Open(to)
	}
	return os.Open(d.file(name))
}

func (d dirFS) Stat(name string) (fs.FileInfo, error)      { return d.v.Stat(d.file(name)) }
func (d dirFS) ReadDir(name string) ([]fs.DirEntry, error) { return d.v.ReadDir(d.file(name)) }

// namedInfo is what is known about a file that has another name in the
// overlay.
type namedInfo struct {
	os.FileInfo
	name string
}

func (i namedInfo) Name() string { return i.name }

// folderInfo is a folder, by name, that only the overlay has.
type folderInfo string

func (i folderInfo) Name() string     { return string(i) }
func (folderInfo) Size() int64        { return 0 }
func (folderInfo) Mode() fs.FileMode  { return fs.ModeDir | 0o755 }
func (folderInfo) ModTime() time.Time { return time.Unix(0, 0) }
func (folderInfo) IsDir() bool        { return true }
func (folderInfo) Sys() any           { return nil }
