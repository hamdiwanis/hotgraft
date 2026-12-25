package main

import (
	"maps"
	"slices"

	"github.com/hamdiwanis/hotgraft/internal/build"
	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// weaker reports whether the new object of a package may tell its importers
// less about what its functions leave alone than the old one, by which the
// importers were compiled.
func weaker(old, new string) bool {
	was, err := build.ExportData(old)
	if err != nil {
		return true
	}
	now, err := build.ExportData(new)
	return err != nil || diff.Weaker(was, now)
}

const stillThere = ", which is still running"

// escapes looks for old code that calls a function which may now keep the
// address of a variable on its stack. If that can run after the patch in any
// case, why is a reason to restart. Otherwise left has the functions that no
// goroutine may be in when the patch takes effect, each with the reason if one
// is (proto.Request.Left). remains is what the sessions of the program have in
// session.remains.
func escapes(edits []edit, remains []diff.Remains) (left map[string]string, why []string) {
	var rs []*diff.Result
	for _, e := range edits {
		rs = append(rs, e.d)
	}
	left = map[string]string{}
	told := map[string]bool{}
	for _, e := range diff.Escapes(rs, remains...) {
		does := " may now keep a variable"
		if e.Leak != nil {
			switch e.Leak.To {
			case "heap":
				does = " now keeps "
			case "call":
				does = " now uses the results of "
			default:
				does = " now returns "
			}
			does += e.Leak.Name + ", which can be"
		}
		reason := shortName(e.Func) + does + " on the stack of " + shortName(e.Caller)
		switch {
		case e.Held:
			reason += "'s old code"
		case e.Caller != "main.main": // which never returns
			left[e.Caller] = reason + stillThere
			continue
		default:
			reason += stillThere
		}
		if !told[e.Func] {
			told[e.Func] = true
			why = append(why, reason)
		}
	}
	return left, why
}

// leave completes req.Left. A function whose signature changed is not
// redirected: those that call it lead to its old code for as long as they run.
func leave(req *proto.Request, r *diff.Replaced) {
	if r == nil {
		return
	}
	for _, f := range slices.Sorted(maps.Keys(r.Funcs)) {
		if why, ok := req.Left[f]; ok {
			for caller := range req.Leave {
				if _, ok := req.Left[caller]; !ok {
					req.Left[caller] = why
				}
			}
		}
	}
}
