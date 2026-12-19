// Package diff compares two compilations of the same package and reports
// which functions changed, so they can be patched without naming them.
package diff

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"hash"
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
// enclosing function: F.func1, F.func1.2, F.gowrap1, F.deferwrap1, and the
// bodies of range-over-func loops, F-range1.
var closureSuffix = regexp.MustCompile(`(\.(func|gowrap|deferwrap)\d+|-range\d+)(\.(func|gowrap|deferwrap)?\d+|-range\d+)*$`)

// lastClosure matches the innermost closure step, to find a closure's
// immediate parent (F.func1.2 -> F.func1).
var lastClosure = regexp.MustCompile(`(\.((func|gowrap|deferwrap)\d+|\d+)|-range\d+)$`)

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
	// Symbol names spell the package path with some characters escaped (a
	// dot in its last element, for one).
	prefix := obj.PathToPrefix(pkgPath)
	oldFP := fingerprints(oldSyms, prefix)
	newFP := fingerprints(newSyms, prefix)

	changed := map[string]bool{}
	res := &Result{}
	// Initialization runs once, at startup: a patch cannot run it again.
	// Closures it creates (var h = func() {...}) are patched like others.
	for name := range union(oldFP, newFP) {
		if isInit(name, prefix) && oldFP[name] != newFP[name] {
			res.Warnings = append(res.Warnings, "initialization changed (it only runs at startup): "+name)
		}
	}
	for name, fp := range newFP {
		parent := closureSuffix.ReplaceAllString(name, "")
		if old, ok := oldFP[name]; ok && old == fp || isInit(name, prefix) {
			continue
		}
		if _, existed := oldFP[parent]; !existed {
			if parent == name {
				res.Added = append(res.Added, name)
			}
			continue
		}
		// A closure created during initialization (a handler registered in
		// init) is patched with its parent, which never runs again.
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
	local := prefix + ".."
	for name, ns := range newSyms {
		if symkind.IsText(ns.Kind) || funcData(newSyms, name) {
			continue
		}
		old, ok := oldSyms[name]
		if !ok {
			// A new variable with a static or zero initial value is laid out
			// by the compiler and loads with the patch. One that the
			// package's init computes would stay zero, so it restarts.
			if isGlobal(name, prefix) && initWrites(newSyms, prefix, name) {
				res.Warnings = append(res.Warnings, "new global set by init (not supported yet): "+name)
			}
			continue
		}
		switch {
		case strings.HasPrefix(name, "type:"+prefix+"."):
			// Compare what the descriptor points to as well: swapping two
			// fields of the same type, or changing a field from *A to *B,
			// leaves its bytes alone and changes only its relocations.
			if contentHash(oldSyms, local, old) != contentHash(newSyms, local, ns) {
				res.Warnings = append(res.Warnings, "type changed (not supported): "+strings.TrimPrefix(name, "type:"))
			}
		case isGlobal(name, prefix):
			switch {
			case old.Size != ns.Size || old.Type != ns.Type:
				res.Warnings = append(res.Warnings, "global changed type (not supported): "+name)
			case contentHash(oldSyms, local, old) != contentHash(newSyms, local, ns):
				// The running program holds the variable's current value; a
				// new initial value only takes effect from a fresh start.
				res.Warnings = append(res.Warnings, "initial value changed (it only applies at startup): "+name)
			}
		}
	}
	slices.Sort(res.Warnings)
	return res, nil
}

// isGlobal reports whether name is a package-level variable of the package
// with symbol prefix prefix, not compiler-generated data.
func isGlobal(name, prefix string) bool {
	return strings.HasPrefix(name, prefix+".") && !strings.HasPrefix(name, prefix+"..") &&
		!strings.Contains(name, "·") && !strings.HasPrefix(name, "type:")
}

// isInit reports whether name is the package's initialization function or
// one of its init() functions (pkg.init, pkg.init.0, ...).
func isInit(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix+".init")
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	n, ok := strings.CutPrefix(rest, ".")
	return ok && n != "" && strings.Trim(n, "0123456789") == ""
}

func union(a, b map[string][32]byte) map[string]bool {
	out := map[string]bool{}
	for k := range a {
		out[k] = true
	}
	for k := range b {
		out[k] = true
	}
	return out
}

// contentHash hashes a data symbol's bytes and what it refers to.
func contentHash(syms map[string]*obj.ObjSymbol, local string, s *obj.ObjSymbol) string {
	h := sha256.New()
	h.Write(s.Data)
	writeRelocs(h, syms, local, s, 0)
	return string(h.Sum(nil))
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
// the package with symbol prefix prefix. References to the package's own
// compiler-generated data (pkg..stmp_N and friends) are hashed by content,
// because their numbering shifts whenever another function in the file
// changes.
func fingerprints(syms map[string]*obj.ObjSymbol, prefix string) map[string][32]byte {
	local := prefix + ".."
	out := map[string][32]byte{}
	for name, s := range syms {
		// DupOK text is compiler-generated and identical in every package that
		// emits it, except generic instantiations (F[go.shape.T]), which carry
		// the package's own code.
		if !symkind.IsText(s.Kind) || (s.DupOK && !strings.Contains(name, "[")) || !strings.HasPrefix(name, prefix+".") ||
			strings.HasPrefix(name, local) {
			continue
		}
		h := sha256.New()
		h.Write(s.Data)
		writeRelocs(h, syms, local, s, 0)
		var sum [32]byte
		copy(sum[:], h.Sum(nil))
		out[name] = sum
	}
	return out
}

func writeRelocs(h hash.Hash, syms map[string]*obj.ObjSymbol, local string, s *obj.ObjSymbol, depth int) {
	var buf [8]byte
	for _, r := range s.Reloc {
		binary.LittleEndian.PutUint64(buf[:], uint64(r.Offset)<<32|uint64(r.Type)<<16|uint64(r.Size))
		h.Write(buf[:])
		binary.LittleEndian.PutUint64(buf[:], uint64(r.Add))
		h.Write(buf[:])
		h.Write([]byte(relocTarget(syms, local, r.SymName, depth)))
		h.Write([]byte{0})
	}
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
	writeRelocs(h, syms, local, t, depth+1)
	return "content:" + string(h.Sum(nil))
}

// initWrites reports whether the package's init function (or a function it
// calls in the same package, such as an initializer's closure) refers to the
// variable name: then its initial value is computed at run time. prefix is
// the package's symbol prefix.
func initWrites(syms map[string]*obj.ObjSymbol, prefix, name string) bool {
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
			if strings.HasPrefix(r.SymName, prefix+".init") && visit(r.SymName) {
				return true
			}
		}
		return false
	}
	return visit(prefix + ".init")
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

// Signatures returns the signature of every function and method declared in
// the Go files, keyed by name ("F", "T.M"), without parameter names. Code
// compiled against one signature cannot call a body built for another, so
// hgo restarts when one changes.
func Signatures(files []string) (map[string]string, error) {
	fset := token.NewFileSet()
	out := map[string]string{}
	expr := func(e ast.Expr) string {
		var sb strings.Builder
		_ = printer.Fprint(&sb, fset, e)
		return sb.String()
	}
	fields := func(l *ast.FieldList) string {
		if l == nil {
			return "()"
		}
		var parts []string
		for _, f := range l.List {
			for range max(1, len(f.Names)) {
				parts = append(parts, expr(f.Type))
			}
		}
		return "(" + strings.Join(parts, ", ") + ")"
	}
	for _, file := range files {
		af, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, d := range af.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Name.Name == "init" || fd.Name.Name == "_" {
				continue
			}
			key, sig := fd.Name.Name, ""
			if fd.Recv != nil && len(fd.Recv.List) == 1 {
				recv := fd.Recv.List[0].Type
				sig = expr(recv) + " "
				base := recv
				for {
					switch t := base.(type) {
					case *ast.StarExpr:
						base = t.X
						continue
					case *ast.IndexExpr:
						base = t.X
						continue
					case *ast.IndexListExpr:
						base = t.X
						continue
					case *ast.ParenExpr:
						base = t.X
						continue
					}
					break
				}
				key = expr(base) + "." + key
			}
			sig += "func" + fields(fd.Type.TypeParams) + fields(fd.Type.Params) + fields(fd.Type.Results)
			out[key] = sig
		}
	}
	return out, nil
}

// SignatureChanges lists the functions whose signature differs between two
// results of Signatures. Added and removed functions are not listed.
func SignatureChanges(old, new map[string]string) []string {
	var out []string
	for name, sig := range new {
		if o, ok := old[name]; ok && o != sig {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// API hashes what code importing the package compiles against: constants
// (their values are copied into importers), types, the types of variables,
// function and method signatures, and the bodies of generic functions (each
// importer compiles its own instances). Ordinary function bodies are left
// out: with inlining off, importers only call them. Positions and comments
// are not part of it.
func API(files []string) (string, error) {
	fset := token.NewFileSet()
	h := sha256.New()
	print := func(n any) {
		_ = printer.Fprint(h, fset, n)
		h.Write([]byte{0})
	}
	for _, file := range files {
		af, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return "", err
		}
		for _, d := range af.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok == token.IMPORT {
					continue
				}
				if d.Tok == token.VAR {
					for _, sp := range d.Specs {
						vs := sp.(*ast.ValueSpec)
						for _, n := range vs.Names {
							h.Write([]byte(n.Name + " "))
						}
						if vs.Type != nil {
							print(vs.Type)
						} else {
							// The type comes from the values: a literal's
							// kind or type is enough.
							for _, v := range vs.Values {
								switch v := v.(type) {
								case *ast.BasicLit:
									h.Write([]byte(v.Kind.String()))
								case *ast.CompositeLit:
									print(v.Type)
								default:
									print(v)
								}
							}
						}
					}
					continue
				}
				print(d)
			case *ast.FuncDecl:
				generic := d.Type.TypeParams != nil
				if d.Recv != nil && len(d.Recv.List) == 1 {
					t := d.Recv.List[0].Type
					if s, ok := t.(*ast.StarExpr); ok {
						t = s.X
					}
					switch t.(type) {
					case *ast.IndexExpr, *ast.IndexListExpr:
						generic = true
					}
					print(d.Recv)
				}
				h.Write([]byte(d.Name.Name))
				print(d.Type)
				if generic && d.Body != nil {
					print(d.Body)
				}
			}
		}
	}
	return fmt.Sprintf("%x", h.Sum(nil)), nil
}
