package diff

import (
	"maps"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// Past is what code refers to that the program has and the source no longer
// does: earlier versions of functions. A goroutine can still be in one, and a
// value that one made can be anywhere. See replace.go.
type Past struct {
	// Calls has the functions that earlier versions of a function called, by
	// the caller. Closures have the names of the newest code.
	Calls map[string]map[string]bool
	// Values are the functions whose address has been in a value, and those
	// that a closure calls which kept its old code.
	Values map[string]bool
}

func newPast() *Past {
	return &Past{Calls: map[string]map[string]bool{}, Values: map[string]bool{}}
}

// Add adds what a save has replaced: all of its results. replaced is what
// Replace returned for it, nil if that was not called.
func (p *Past) Add(replaced *Replaced, results ...*Result) {
	if p.Calls == nil {
		*p = *newPast()
	}
	closures := map[string]string{}
	for _, d := range results {
		maps.Copy(closures, d.Closures)
		if d.Past == nil {
			continue
		}
		for caller, funcs := range d.Past.Calls {
			p.call(caller, funcs)
		}
		maps.Copy(p.Values, d.Past.Values)
	}
	// The closures get their new names all at once: some swap them.
	moved := map[string]map[string]bool{}
	for old := range closures {
		if calls, ok := p.Calls[old]; ok {
			moved[old] = calls
			delete(p.Calls, old)
		}
	}
	for old, calls := range moved {
		if name := closures[old]; name != "" {
			p.call(name, calls)
		} else {
			maps.Copy(p.Values, calls)
		}
	}
	if replaced == nil {
		return
	}
	// Nothing calls those any more. The names are now others'.
	for caller, funcs := range p.Calls {
		maps.DeleteFunc(funcs, func(f string, _ bool) bool { return replaced.has(f) })
		if len(funcs) == 0 {
			delete(p.Calls, caller)
		}
	}
}

func (p *Past) call(caller string, funcs map[string]bool) {
	if p.Calls[caller] == nil {
		p.Calls[caller] = map[string]bool{}
	}
	maps.Copy(p.Calls[caller], funcs)
}

// past returns what the code of o refers to that n does not have. closures is as
// in Replaced.leave, and wrappers is Result.Wrappers.
func past(o, n *side, closures map[string]string, wrappers []string) *Past {
	p := newPast()
	for name, s := range o.syms {
		now := n.syms[name]
		switch {
		case strings.HasPrefix(name, "type:"):
			if now != nil {
				continue
			}
			for _, f := range methodCode(s, o.syms) {
				p.Values[f[0]], p.Values[f[1]] = true, true
			}
		case !symkind.IsText(s.Kind):
			// Also if the new code has it: it is easier than to compare.
			for _, r := range s.Reloc {
				if t := o.syms[r.SymName]; mayBeFunc(r.SymName) && (t == nil || symkind.IsText(t.Kind)) && !strings.HasSuffix(name, ".wrapinfo") {
					p.Values[r.SymName] = true
				}
			}
		case now != nil && o.fp[name] == n.fp[name] && !slices.Contains(wrappers, name):
		default:
			p.replaced(o, name, s, closures)
		}
	}
	return p
}

// replaced adds what the old function name refers to.
func (p *Past) replaced(o *side, name string, s *obj.ObjSymbol, closures map[string]string) {
	calls := map[string]bool{}
	for _, r := range s.Reloc {
		if !mayBeFunc(r.SymName) {
			continue
		}
		if reloctype.IsDirectCall(r.Type) {
			calls[r.SymName] = true
		} else if t := o.syms[r.SymName]; t != nil && symkind.IsText(t.Kind) {
			p.Values[r.SymName] = true
		}
	}
	if len(calls) == 0 {
		return
	}
	owners, lost := o.owners(name, closures)
	if lost != "" {
		maps.Copy(p.Values, calls)
		return
	}
	for _, f := range owners {
		p.call(f, calls)
	}
}
