package diff

import (
	"bytes"
	"encoding/binary"
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A variable with a //go:embed line has the contents of its files as its
// initial value. The compiler lays that out by itself
// (cmd/compile/internal/staticdata/embed.go). An embed.FS X is a pointer to the
// read-only data X.files: a slice, and behind it its array, with the name, the
// contents and the hash of each file, and with a name that ends in a slash for
// each folder.

// EmbedVar is a variable whose embedded files changed.
type EmbedVar struct {
	Name     string // the symbol
	Kind     proto.EmbedKind
	Was, Now []EmbedFile // one without a name for a string or a []byte
}

// EmbedFile is a file or a folder in such a variable.
type EmbedFile struct {
	Name string
	Data []byte
	Hash string // of an embed.FS, as the compiler has it
}

// Shrinks reports whether code that looked at the old contents may find less in
// the variable. It doesn't in an embed.FS: that code has the old list of files.
func (v EmbedVar) Shrinks() bool {
	return v.Kind != proto.EmbedFS && len(v.Now[0].Data) < len(v.Was[0].Data)
}

// Value is the variable as Pointers.To expects it.
func (v EmbedVar) Value() Value {
	return Value{Value: proto.Value{Name: v.Name}, typ: "type:" + string(v.Kind)}
}

// The layout of an embed.FS's data. The agent checks that package embed still
// has it so.
const (
	sliceSize     = 24
	embedFileSize = 48 // two strings and a hash
	embedHashSize = 16
)

// Embedding returns the package-level variables that have a //go:embed line in
// the source of a package, with what is in those lines.
func Embedding(sources map[string][]byte) map[string]string {
	out := map[string]string{}
	for file, src := range sources {
		if !bytes.Contains(src, []byte("//go:embed")) {
			continue
		}
		af, err := parser.ParseFile(token.NewFileSet(), file, src, parser.ParseComments)
		if err != nil {
			continue // it compiled, so this does not happen
		}
		var specs []*ast.ValueSpec // in the order of the source
		for _, d := range af.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
				for _, sp := range gd.Specs {
					specs = append(specs, sp.(*ast.ValueSpec))
				}
			}
		}
		for _, group := range af.Comments {
			for _, c := range group.List {
				if !strings.HasPrefix(c.Text, "//go:embed ") && !strings.HasPrefix(c.Text, "//go:embed\t") {
					continue
				}
				// The line is for the next declaration, maybe after other comments.
				if i := slices.IndexFunc(specs, func(sp *ast.ValueSpec) bool { return sp.Pos() > c.Pos() }); i >= 0 {
					for _, n := range specs[i].Names {
						out[n.Name] += strings.TrimSpace(strings.TrimPrefix(c.Text, "//go:embed")) + "\n"
					}
				}
			}
		}
	}
	return out
}

// embedVar returns what the variable name embeds, which has a //go:embed line. ok
// is false if it is not laid out as expected.
func embedVar(syms map[string]*obj.ObjSymbol, name string) (kind proto.EmbedKind, files []EmbedFile, ok bool) {
	s := syms[name]
	if s == nil || s.Kind != symkind.SDATA || len(s.Reloc) != 1 || s.Reloc[0].Offset != 0 {
		return "", nil, false
	}
	to := syms[s.Reloc[0].SymName]
	if to == nil {
		return "", nil, false
	}
	// text returns the string or the slice at an offset in s.
	text := func(s *obj.ObjSymbol, off int, refs map[int]obj.Reloc) ([]byte, bool) {
		n := binary.LittleEndian.Uint64(s.Data[off+8:])
		r, ok := refs[off]
		if !ok {
			return nil, n == 0
		}
		t := syms[r.SymName]
		if t == nil || r.Add != 0 || r.Size != 8 || r.Type != reloctype.R_ADDR && r.Type != reloctype.R_WEAKADDR || n > uint64(t.Size) {
			return nil, false
		}
		data := make([]byte, n) // what is zero at the end can be missing
		copy(data, t.Data)
		return data, true
	}
	switch {
	case len(s.Data) == 8 && to.Name == name+".files":
		if len(to.Data) < sliceSize || (len(to.Data)-sliceSize)%embedFileSize != 0 {
			return "", nil, false
		}
		n := (len(to.Data) - sliceSize) / embedFileSize
		refs := make(map[int]obj.Reloc, len(to.Reloc))
		for _, r := range to.Reloc {
			refs[r.Offset] = r
		}
		if first := refs[0]; first.SymName != to.Name || first.Add != sliceSize || binary.LittleEndian.Uint64(to.Data[8:]) != uint64(n) || binary.LittleEndian.Uint64(to.Data[16:]) != uint64(n) {
			return "", nil, false
		}
		for i := range n {
			at := sliceSize + i*embedFileSize
			name, ok1 := text(to, at, refs)
			data, ok2 := text(to, at+16, refs)
			if !ok1 || !ok2 {
				return "", nil, false
			}
			files = append(files, EmbedFile{string(name), data, string(to.Data[at+32:][:embedHashSize])})
		}
		return proto.EmbedFS, files, true
	case len(s.Data) == 16:
		kind = proto.EmbedString
	case len(s.Data) == 24:
		kind = proto.EmbedBytes
	default:
		return "", nil, false
	}
	data, ok := text(s, 0, map[int]obj.Reloc{0: s.Reloc[0]})
	return kind, []EmbedFile{{Data: data}}, ok
}

// embedded returns the variable that has embedded files and the symbol name, or
// its list of files, "" if that is something else.
func (o Object) embedded(name, prefix string) string {
	for _, v := range []string{name, strings.TrimSuffix(name, ".files")} {
		if short, ok := strings.CutPrefix(v, prefix+"."); ok && o.Embeds[short] {
			return v
		}
	}
	return ""
}

// embedChange describes how the files of the variable name changed. ok is false
// if one of the objects does not have it as expected, or if it has another type.
func embedChange(old, new map[string]*obj.ObjSymbol, name string) (v EmbedVar, ok bool) {
	was, before, ok := embedVar(old, name)
	if !ok {
		return v, false
	}
	now, after, ok := embedVar(new, name)
	return EmbedVar{name, now, before, after}, ok && was == now
}
