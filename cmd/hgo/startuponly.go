package main

import (
	"path/filepath"
	"slices"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// startupOnly returns those of the functions that edits patched which only main
// or an init function called, when the program started, and that nothing calls
// again (internal/diff/startuponly.go). at is proto.Response.Main. hgo test
// has none: it restarts for them.
func (r *runner) startupOnly(edits []edit, at []proto.Frame) []string {
	var funcs []string
	for _, e := range edits {
		if !e.c.same { // the source is as it was: a restart would change nothing
			funcs = append(funcs, e.d.Changed...)
		}
	}
	if len(funcs) == 0 || len(at) == 0 || r.tests != nil {
		return nil
	}
	var sessions []*session
	var prefixes []string
	for _, s := range r.sessions {
		sessions = append(sessions, s)
		if s.pkgPath != "" {
			prefixes = append(prefixes, diff.SymbolPrefix(s.pkgPath))
		}
	}
	var pkgs []diff.Own
	for _, s := range sessions {
		if s.cgo || s.pkgPath == "" {
			continue
		}
		own := diff.Own{Path: s.pkgPath, Object: s.base, Source: func(name string) string { return build.FS.Actual(filepath.Join(s.dir, name)) }}
		own.Links = func() (*diff.Links, error) {
			if s.links == nil {
				l, err := diff.ReadLinks(s.base, s.pkgPath, prefixes)
				if err != nil {
					return nil, err
				}
				s.links = l
			}
			return s.links, nil
		}
		for _, user := range importing(s, sessions)[1:] {
			if user.cgo {
				own.Hidden = true
			} else {
				own.Users = append(own.Users, user.pkgPath)
			}
		}
		pkgs = append(pkgs, own)
	}
	var only []string
	err := caught(func() (err error) { // the patch is right without it
		only, err = diff.StartupOnly(sortedOnce(funcs), pkgs, &r.signatures.past, at)
		return err
	})
	if err != nil {
		details("which functions only run at startup: %v", err)
	}
	// If only a handler in routes changed, the one that exists has the new code.
	return slices.DeleteFunc(only, func(f string) bool {
		return slices.ContainsFunc(edits, func(e edit) bool {
			return slices.ContainsFunc(e.d.Inside[f], func(closure string) bool { return !slices.Contains(only, closure) })
		})
	})
}

// atStartup says that a patch of the functions changes nothing by itself.
func atStartup(funcs []string) {
	if len(funcs) == 0 {
		return
	}
	is := " is"
	if len(funcs) > 1 {
		is = " are"
	}
	detail(names(funcs) + is + " only called at startup: reload.OnPatch or hgo restart runs the new code")
}
