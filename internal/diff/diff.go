// Package diff compares two compilations of the same package and reports
// which functions changed, so they can be patched without naming them.
package diff

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"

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

// lastClosure matches the innermost closure step, to find a closure's
// immediate parent (F.func1.2 -> F.func1).
var lastClosure = regexp.MustCompile(`\.((func|gowrap|deferwrap)\d+|\d+)$`)

// closureCtx prefixes the type of a closure's context (its captured
// variables), which the enclosing function allocates.
const closureCtx = "type:noalg.struct { F uintptr"

// Objects compares two objects of package pkgPath ("main" for a main package).
func Objects(oldFile, newFile, pkgPath string) (*Result, error) {
	oldSyms, err := readSymbols(oldFile, pkgPath)
	if err != nil {
		return nil, fmt.Errorf("diff: read %s: %w", oldFile, err)
	}
	newSyms, err := readSymbols(newFile, pkgPath)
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
		// A closure created before the patch keeps running its old code
		// unless it is redirected too. That is only safe when its captured
		// variables are laid out the same way, see sameClosures.
		if name != parent {
			if _, existed := oldFP[name]; existed && sameClosures(oldSyms, newSyms, name) {
				changed[name] = true
			}
		}
	}
	for name := range changed {
		res.Changed = append(res.Changed, name)
	}
	slices.Sort(res.Changed)
	slices.Sort(res.Added)

	// Type descriptors and globals of this package that changed shape.
	for name, ns := range newSyms {
		if symkind.IsText(ns.Kind) || funcData(newSyms, name) {
			continue
		}
		old, ok := oldSyms[name]
		if !ok {
			// A new variable with a static or zero initial value is laid out
			// by the compiler and loads with the patch. One that the
			// package's init computes would stay zero, so it restarts.
			if isGlobal(name, pkgPath) && initWrites(newSyms, pkgPath, name) {
				res.Warnings = append(res.Warnings, "new global set by init (not supported yet): "+name)
			}
			continue
		}
		switch {
		case strings.HasPrefix(name, "type:"+pkgPath+"."):
			if !slices.Equal(old.Data, ns.Data) {
				res.Warnings = append(res.Warnings, "type changed (not supported): "+strings.TrimPrefix(name, "type:"))
			}
		case isGlobal(name, pkgPath):
			if old.Size != ns.Size {
				res.Warnings = append(res.Warnings, "global changed size (not supported): "+name)
			}
		}
	}
	slices.Sort(res.Warnings)
	return res, nil
}

// isGlobal reports whether name is a package-level variable of pkgPath, not
// compiler-generated data.
func isGlobal(name, pkgPath string) bool {
	return strings.HasPrefix(name, pkgPath+".") && !strings.HasPrefix(name, pkgPath+"..") &&
		!strings.Contains(name, "·") && !strings.HasPrefix(name, "type:")
}

// funcData reports whether name is data the compiler attaches to a function
// (F.argliveinfo, F.stkobj, F.opendefer, F.arginfo1, ...): it changes with
// the function's body and is loaded with it.
func funcData(syms map[string]*obj.ObjSymbol, name string) bool {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 {
		return false
	}
	f, ok := syms[name[:i]]
	return ok && symkind.IsText(f.Kind)
}

// sameClosures reports whether closure's immediate parent allocates the same
// closure contexts, in the same order, in both objects. Closures are numbered
// by position, so if the parent creates the same sequence of context types,
// closure N captures the same variables in the same layout before and after.
func sameClosures(oldSyms, newSyms map[string]*obj.ObjSymbol, closure string) bool {
	parent := lastClosure.ReplaceAllString(closure, "")
	o, n := oldSyms[parent], newSyms[parent]
	if o == nil || n == nil {
		return false
	}
	return slices.Equal(ctxTypes(o), ctxTypes(n))
}

func ctxTypes(s *obj.ObjSymbol) []string {
	var out []string
	for _, r := range s.Reloc {
		if strings.HasPrefix(r.SymName, closureCtx) {
			out = append(out, r.SymName)
		}
	}
	return out
}

// fingerprints hashes the code and relocations of every function defined by
// the package. References to the package's own compiler-generated data
// (pkg..stmp_N and friends) are hashed by content, because their numbering
// shifts whenever another function in the file changes.
func fingerprints(syms map[string]*obj.ObjSymbol, pkgPath string) map[string][32]byte {
	local := pkgPath + ".."
	out := map[string][32]byte{}
	for name, s := range syms {
		// DupOK text is compiler-generated and identical in every package that
		// emits it, except generic instantiations (F[go.shape.T]), which carry
		// the package's own code.
		if !symkind.IsText(s.Kind) || (s.DupOK && !strings.Contains(name, "[")) || !strings.HasPrefix(name, pkgPath+".") ||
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
			h.Write([]byte(relocTarget(syms, local, r.SymName, 0)))
			h.Write([]byte{0})
		}
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		out[name] = sum
	}
	return out
}

// relocTarget names a relocation target for fingerprinting. Compiler-made
// local data (pkg..stmp_N, pkg..dict, ...) is numbered per compilation, so it
// is identified by its content instead: its bytes and, recursively, what it
// points to. A string literal is reached that way (code -> pkg..stmp_N ->
// string bytes), so editing it changes the fingerprint even when the length
// stays the same. Content-addressed symbols (no name, or go:string...) are
// hashed by content too.
func relocTarget(syms map[string]*obj.ObjSymbol, local, name string, depth int) string {
	t, ok := syms[name]
	if !ok || symkind.IsText(t.Kind) || depth > 8 {
		return name
	}
	if !(strings.HasPrefix(name, local) || name == "" || strings.HasPrefix(name, "go:string") || strings.HasPrefix(name, "go:")) {
		return name
	}
	h := sha256.New()
	h.Write(t.Data)
	var buf [8]byte
	for _, r := range t.Reloc {
		binary.LittleEndian.PutUint64(buf[:], uint64(r.Offset)<<32|uint64(r.Type)<<16|uint64(r.Size))
		h.Write(buf[:])
		binary.LittleEndian.PutUint64(buf[:], uint64(r.Add))
		h.Write(buf[:])
		h.Write([]byte(relocTarget(syms, local, r.SymName, depth+1)))
		h.Write([]byte{0})
	}
	return "content:" + string(h.Sum(nil))
}

// initWrites reports whether the package's init function (or a function it
// calls in the same package, such as an initializer's closure) refers to the
// variable name: then its initial value is computed at run time.
func initWrites(syms map[string]*obj.ObjSymbol, pkgPath, name string) bool {
	seen := map[string]bool{}
	var visit func(fn string) bool
	visit = func(fn string) bool {
		if seen[fn] {
			return false
		}
		seen[fn] = true
		s, ok := syms[fn]
		if !ok || !symkind.IsText(s.Kind) {
			return false
		}
		for _, r := range s.Reloc {
			if r.SymName == name {
				return true
			}
			if strings.HasPrefix(r.SymName, pkgPath+".init") && visit(r.SymName) {
				return true
			}
		}
		return false
	}
	return visit(pkgPath + ".init")
}

// symCache keeps recently parsed objects by content: the new object of one
// save is the old object of the next, so each compilation is parsed once.
var symCache struct {
	sync.Mutex
	keys []string
	syms map[string]map[string]*obj.ObjSymbol
}

func readSymbols(file, pkgPath string) (map[string]*obj.ObjSymbol, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	key := pkgPath + "\x00" + string(sum[:])
	symCache.Lock()
	defer symCache.Unlock()
	if s, ok := symCache.syms[key]; ok {
		return s, nil
	}
	s, err := link.ReadObjSymbols(file, pkgPath)
	if err != nil {
		return nil, err
	}
	if symCache.syms == nil {
		symCache.syms = map[string]map[string]*obj.ObjSymbol{}
	}
	if len(symCache.keys) >= 16 {
		delete(symCache.syms, symCache.keys[0])
		symCache.keys = symCache.keys[1:]
	}
	symCache.keys = append(symCache.keys, key)
	symCache.syms[key] = s
	return s, nil
}
