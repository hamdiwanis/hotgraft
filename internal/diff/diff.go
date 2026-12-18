// Package diff compares two compilations of the same package and reports
// which functions changed, so they can be patched without naming them.
package diff

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/link"
	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// Result lists what changed between the old and new object.
type Result struct {
	Changed  []string // existing functions whose body changed: patch these
	Added    []string // new functions; loaded automatically if a changed function uses them
	Warnings []string // changes hotgraft cannot apply (types, globals)
}

// closureSuffix matches compiler-generated functions that belong to their
// enclosing function: F.func1, F.func1.2, F.gowrap1, F.deferwrap1.
var closureSuffix = regexp.MustCompile(`\.(func|gowrap|deferwrap)\d+(\.\d+)*$`)

// Objects compares two objects of package pkgPath ("main" for a main package).
func Objects(oldFile, newFile, pkgPath string) (*Result, error) {
	oldSyms, err := link.ReadObjSymbols(oldFile, pkgPath)
	if err != nil {
		return nil, fmt.Errorf("diff: read %s: %w", oldFile, err)
	}
	newSyms, err := link.ReadObjSymbols(newFile, pkgPath)
	if err != nil {
		return nil, fmt.Errorf("diff: read %s: %w", newFile, err)
	}
	oldFP := fingerprints(oldSyms, pkgPath)
	newFP := fingerprints(newSyms, pkgPath)

	changed := map[string]bool{}
	res := &Result{}
	for name, fp := range newFP {
		parent := closureSuffix.ReplaceAllString(name, "")
		if old, ok := oldFP[name]; ok && old == fp {
			continue
		}
		if _, existed := oldFP[parent]; !existed {
			if parent == name {
				res.Added = append(res.Added, name)
			}
			continue
		}
		changed[parent] = true
	}
	for name := range changed {
		res.Changed = append(res.Changed, name)
	}
	slices.Sort(res.Changed)
	slices.Sort(res.Added)

	// Type descriptors and globals of this package that changed shape.
	for name, ns := range newSyms {
		os, ok := oldSyms[name]
		if !ok || symkind.IsText(ns.Kind) {
			continue
		}
		switch {
		case strings.HasPrefix(name, "type:"+pkgPath+"."):
			if !slices.Equal(os.Data, ns.Data) {
				res.Warnings = append(res.Warnings, "type changed (not supported): "+strings.TrimPrefix(name, "type:"))
			}
		case strings.HasPrefix(name, pkgPath+".") && !strings.HasPrefix(name, pkgPath+"..") && !strings.Contains(name, "·"):
			if os.Size != ns.Size {
				res.Warnings = append(res.Warnings, "global changed size (not supported): "+name)
			}
		}
	}
	slices.Sort(res.Warnings)
	return res, nil
}

// fingerprints hashes the code and relocations of every function defined by
// the package. References to the package's own compiler-generated data
// (pkg..stmp_N and friends) are hashed by content, because their numbering
// shifts whenever another function in the file changes.
func fingerprints(syms map[string]*obj.ObjSymbol, pkgPath string) map[string][32]byte {
	local := pkgPath + ".."
	out := map[string][32]byte{}
	for name, s := range syms {
		if !symkind.IsText(s.Kind) || s.DupOK || !strings.HasPrefix(name, pkgPath+".") ||
			strings.HasPrefix(name, local) || name == pkgPath+".init" {
			continue
		}
		h := sha256.New()
		h.Write(s.Data)
		var buf [8]byte
		for _, r := range s.Reloc {
			binary.LittleEndian.PutUint64(buf[:], uint64(r.Offset)<<32|uint64(r.Type)<<16|uint64(r.Size))
			h.Write(buf[:])
			binary.LittleEndian.PutUint64(buf[:], uint64(r.Add))
			h.Write(buf[:])
			target := r.SymName
			if t, ok := syms[target]; ok && strings.HasPrefix(target, local) && !symkind.IsText(t.Kind) {
				sum := sha256.Sum256(t.Data)
				target = "local:" + string(sum[:])
			}
			h.Write([]byte(target))
			h.Write([]byte{0})
		}
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		out[name] = sum
	}
	return out
}
