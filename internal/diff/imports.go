package diff

import (
	"go/ast"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var majorVersion = regexp.MustCompile(`^v[0-9]+$`)

// qualify replaces the names that f uses for the packages it imports by the
// import paths. *model.User is another type once model is another package, but
// it is written the same. f must have been parsed with its identifiers
// resolved, so that f.Unresolved has the names of packages, but not of local
// variables that hide them.
func qualify(f *ast.File) {
	used := map[string]bool{}
	for _, id := range f.Unresolved {
		used[id.Name] = true
	}
	paths := map[string]string{} // by the name the file uses
	var dots, unknown, unnamed []string
	for _, spec := range f.Imports {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch {
		case spec.Name == nil:
			// Only the package itself says what it is called. Usually that is
			// the last part of its path. One that isn't used under that name
			// is called something else.
			unnamed = append(unnamed, p)
			if name := packageName(p); used[name] {
				paths[name] = p
			} else {
				unknown = append(unknown, p)
			}
		case spec.Name.Name == ".":
			dots = append(dots, p)
		case spec.Name.Name != "_":
			paths[spec.Name.Name] = p
		}
	}
	if len(unknown) == 0 {
		unknown = unnamed
	}
	slices.Sort(dots)
	slices.Sort(unknown)
	packages := map[*ast.Ident]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok {
				packages[id] = true
			}
		}
		return true
	})
	for _, id := range f.Unresolved {
		p, ok := paths[id.Name]
		switch {
		case packages[id] && ok:
			id.Name = strconv.Quote(p)
		case packages[id]: // or a variable from another file
			id.Name += strconv.Quote(strings.Join(unknown, " "))
		case len(dots) > 0 && id.IsExported(): // or declared in another file
			id.Name += strconv.Quote(strings.Join(dots, " "))
		}
	}
}

// packageName guesses the name of a package: yaml for gopkg.in/yaml.v3, and
// rand for math/rand/v2.
func packageName(p string) string {
	name := path.Base(p)
	if dir := path.Dir(p); majorVersion.MatchString(name) && dir != "." {
		name = path.Base(dir)
	}
	if i := strings.LastIndexByte(name, '.'); i > 0 && majorVersion.MatchString(name[i+1:]) {
		name = name[:i]
	}
	return name
}
