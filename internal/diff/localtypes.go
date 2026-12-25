package diff

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
)

// LocalTypes returns the number of every type declared inside a function in
// the Go files, given in the order in which they are compiled. The keys say
// where a type is declared, without the folder: the files can be copies.
//
// The compiler tells such types apart by number: main.row·2 is the second one
// of the package, and one more in front of it makes it main.row·3. Values that
// the program holds keep the old type, and the new code would not recognize
// them, or take them for another type of that name.
func LocalTypes(files []string) (map[string]LocalType, error) {
	fset := token.NewFileSet()
	n := 0
	places := map[LocalType]string{}
	count := map[string]int{} // types of one name in one function
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		inits := 0
		for _, d := range f.Decls {
			var place string
			switch d := d.(type) {
			case *ast.FuncDecl:
				place = "func " + d.Name.Name
				if d.Recv != nil && len(d.Recv.List) == 1 {
					place = "method " + receiver(d.Recv.List[0].Type) + "." + d.Name.Name
				} else if d.Name.Name == "init" {
					inits++
					place = fmt.Sprintf("init %d of %s", inits, filepath.Base(file))
				}
			case *ast.GenDecl: // a function literal in a variable's value
				if len(d.Specs) > 0 {
					if v, ok := d.Specs[0].(*ast.ValueSpec); ok {
						place = "var " + v.Names[0].Name
					}
				}
			}
			ast.Inspect(d, func(b ast.Node) bool {
				body, ok := b.(*ast.BlockStmt)
				if !ok {
					return true
				}
				ast.Inspect(body, func(t ast.Node) bool {
					// An alias has no number.
					if t, ok := t.(*ast.TypeSpec); ok && !t.Assign.IsValid() {
						n++
						places[LocalType{t.Name.Name, n}] = place
						count[place+" "+t.Name.Name]++
					}
					return true
				})
				return false
			})
		}
	}
	out := map[string]LocalType{}
	nth := map[string]int{}
	for _, t := range slices.SortedFunc(maps.Keys(places), func(a, b LocalType) int { return a.Number - b.Number }) {
		// With the count: which of two is new cannot be told.
		key := places[t] + " " + t.Name
		nth[key]++
		out[fmt.Sprintf("%s %d/%d", key, nth[key], count[key])] = t
	}
	return out, nil
}

// LocalType is a type declared inside a function.
type LocalType struct {
	Name   string
	Number int
}

// Renumbered lists the types of new, a result of LocalTypes, that have another
// number than in old, or the number that another type of that name had.
func Renumbered(old, new map[string]LocalType) []string {
	had := map[LocalType]string{}
	for key, t := range old {
		had[t] = key
	}
	var out []string
	for key, t := range new {
		o, ok := old[key]
		if k, taken := had[t]; ok && o != t || taken && k != key {
			out = append(out, t.Name)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// receiver returns the name of the type in a method's receiver.
func receiver(e ast.Expr) string {
	for {
		switch t := e.(type) {
		case *ast.StarExpr:
			e = t.X
		case *ast.ParenExpr:
			e = t.X
		case *ast.IndexExpr:
			e = t.X
		case *ast.IndexListExpr:
			e = t.X
		case *ast.Ident:
			return t.Name
		default:
			return ""
		}
	}
}
