package diff

import (
	"go/ast"
	"go/parser"
	"go/token"
)

// MadeErrors returns the package-level variables in sources whose initial value
// is, as it is written there, a call of errors.New or fmt.Errorf. Nothing else has
// such an error before the variable does.
func MadeErrors(sources map[string][]byte) map[string]bool {
	made := map[string]bool{}
	fset := token.NewFileSet()
	for name, src := range sources {
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			continue
		}
		for _, d := range f.Decls {
			d, ok := d.(*ast.GenDecl)
			if !ok || d.Tok != token.VAR {
				continue
			}
			for _, s := range d.Specs {
				s := s.(*ast.ValueSpec)
				if len(s.Values) != len(s.Names) {
					continue
				}
				for i, v := range s.Values {
					if makes(v, f) {
						made[s.Names[i].Name] = true
					}
				}
			}
		}
	}
	return made
}

// makes reports whether e is a call of errors.New or fmt.Errorf in file.
func makes(e ast.Expr, file *ast.File) bool {
	call, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	fun, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := fun.X.(*ast.Ident)
	if !ok || pkg.Obj != nil {
		return false
	}
	path := importedAs(file, pkg.Name)
	return path == "errors" && fun.Sel.Name == "New" || path == "fmt" && fun.Sel.Name == "Errorf"
}
