package diff

import (
	"maps"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// behind returns the variables that old code refers to which nothing takes over
// from: functions that the source no longer has, and closures that keep their
// code. Neither gets a jump, so a call that is under way, or whoever has the
// closure, can get there at any time. That is no problem as long as the
// variables hold what the code was made for, but one whose initial value
// shrinks may not.
//
// Functions that are replaced are left out. The agent sees to it that they don't
// run any more when a variable is set (Request.Leave). closures is what
// matchClosures said about the old closures.
func (r *Replaced) behind(o, n *side, closures map[string]string) []string {
	vars := map[string]bool{}
	for name, s := range o.syms {
		if !symkind.IsText(s.Kind) {
			continue
		}
		root := o.tree.root(name)
		if name == root {
			if now := n.syms[name]; now != nil && symkind.IsText(now.Kind) {
				continue
			}
		} else if closures[name] != "" || same(o, n, root, root) {
			continue
		}
		if r.has(root) {
			continue
		}
		for _, rel := range s.Reloc {
			t := o.syms[rel.SymName]
			switch {
			case t != nil && !isVariable(t), rel.SymName == "", reloctype.IsDirectCall(rel.Type):
			case strings.HasPrefix(rel.SymName, "type:"), strings.HasPrefix(rel.SymName, "go:"), strings.HasSuffix(rel.SymName, "·f"):
			default:
				vars[rel.SymName] = true // it can be another package's
			}
		}
	}
	return slices.Sorted(maps.Keys(vars))
}
