package diff

import (
	"maps"
	"slices"
	"strings"

	"github.com/hamdiwanis/hotgraft/internal/goloader/obj"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/reloctype"
	"github.com/hamdiwanis/hotgraft/internal/goloader/objabi/symkind"
)

// The symbols of the objects say which functions a function calls, but not what
// it does with a function value: a table of handlers is made at startup, and no
// handler runs then. Yet to call a value takes an instruction that is marked
// (R_CALLIND, and for a method of an interface R_USEIFACEMETHOD: a method that
// only passes a call on jumps there), or a function elsewhere that is known to
// call what it is given, or not known. If all that runs has neither, function
// values are only stored.

// reach is what may run when some functions do.
type reach struct {
	code code
	// by has the functions that may run, and the data that they use, with the
	// one of the roots that led there.
	by map[string]string
	// stored has the functions of which there is only a value, likewise: also
	// the methods of a type that gets into an interface.
	stored map[string]string
	// values has those of them of which there is a function value, and methods
	// the others.
	values, methods map[string]bool
	// calls is what function values may be called, and outside has the
	// functions that may be called and are not in the code.
	calls   callees
	outside map[string]bool
	types   map[string]bool // what boxed was called for
}

// callees are the functions that something calls of those it is given: any, all
// function values, all methods, or methods with these names.
type callees struct {
	any, funcs, all bool
	methods         []string
}

// has reports whether the function f, by symbol, can be one of them: there is a
// function value of it, or it is a method of a type that is in an interface.
func (c callees) has(f string, value, method bool) bool {
	return c.any || c.funcs && value || c.all && method || method && slices.Contains(c.methods, f[strings.LastIndexByte(f, '.')+1:])
}

func (c *callees) add(d callees) {
	c.any, c.funcs, c.all, c.methods = c.any || d.any, c.funcs || d.funcs, c.all || d.all, append(c.methods, d.methods...)
}

// interfaceMethod returns what the call of a method of an interface may call: the
// relocation rel has the type and where in it the method is.
func (c code) interfaceMethod(rel obj.Reloc) callees {
	if t := c[rel.SymName]; t != nil {
		for _, r := range t.Reloc {
			if name, ok := strings.CutPrefix(r.SymName, "type:.namedata."); ok && r.Offset == rel.Add {
				if i := strings.IndexAny(name, ".-"); i > 0 {
					return callees{methods: []string{name[:i]}}
				}
			}
		}
	}
	if methods := interfaces[rel.SymName]; methods != nil {
		return callees{methods: methods}
	}
	return callees{all: true}
}

// interfaces are some that the objects of a program do not describe, and their
// methods.
var interfaces = map[string][]string{
	"type:error":                 {"Error"},
	"type:fmt.Stringer":          {"String"},
	"type:io.Reader":             {"Read"},
	"type:io.Writer":             {"Write"},
	"type:io.Closer":             {"Close"},
	"type:io.ReadCloser":         {"Read", "Close"},
	"type:io/fs.FS":              {"Open"},
	"type:io/fs.File":            {"Stat", "Read", "Close"},
	"type:io/fs.DirEntry":        {"Name", "IsDir", "Type", "Info"},
	"type:net/http.Handler":      {"ServeHTTP"},
	"type:net/http.RoundTripper": {"RoundTrip"},
	"type:sort.Interface":        {"Len", "Less", "Swap"},
	"type:context.Context":       {"Deadline", "Done", "Err", "Value"},
	"type:reflect.Type":          {},
	"type:hash.Hash":             {"Write", "Sum", "Reset", "Size", "BlockSize"},
}

// runs finds out what may run when roots do. made returns what has made the
// value of a variable, if that is not in the object; it can be nil.
func (c code) runs(roots []string, made func(variable string) string) *reach {
	r := &reach{code: c, by: map[string]string{}, stored: map[string]string{}, values: map[string]bool{}, methods: map[string]bool{}, outside: map[string]bool{}, types: map[string]bool{}}
	for _, root := range roots {
		r.visit(root, root, made)
		r.callBack(made)
	}
	return r
}

// callBack adds to what may run the function values that may be called.
func (r *reach) callBack(made func(variable string) string) {
	for more := true; more; {
		more = false
		for _, f := range slices.Sorted(maps.Keys(r.stored)) {
			if r.calls.has(f, r.values[f], r.methods[f]) {
				root := r.stored[f]
				delete(r.stored, f)
				if r.code[f] == nil {
					r.leaves(f)
				}
				r.visit(f, root, made)
				more = true
			}
		}
	}
}

// visit notes what runs, and what is used, when the function name runs.
func (r *reach) visit(name, root string, made func(variable string) string) {
	c, todo := r.code, []string{name}
	for len(todo) > 0 {
		name := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if _, ok := r.by[name]; ok {
			continue
		}
		r.by[name] = root
		sym, ok := c[name]
		if !ok || strings.HasPrefix(name, "go:string.") {
			continue
		}
		if made != nil {
			if f := made(name); f != "" {
				todo = append(todo, f)
			}
		}
		for _, rel := range sym.Reloc {
			f, value := strings.CutSuffix(rel.SymName, "·f")
			t, own := c[rel.SymName]
			switch {
			case rel.Type == reloctype.R_USEIFACEMETHOD:
				r.calls.add(c.interfaceMethod(rel))
			case rel.Type == reloctype.R_CALLIND:
				// Of a function value, unless it is one of the above. To count
				// them does not help: the compiler may have left out some.
				r.calls.funcs = true
			case rel.SymName == "":
			case rel.Type == reloctype.R_USEIFACE:
				// A value of the type becomes an interface here.
				r.boxed(rel.SymName, root)
			case isCall(rel.Type):
				todo = append(todo, rel.SymName)
				if !own {
					r.leaves(rel.SymName)
				}
			case strings.HasPrefix(rel.SymName, "type:"), rel.Type == reloctype.R_KEEP, rel.Type == reloctype.R_INITORDER:
				// Allocating a value uses its type too.
			case value:
				r.store(f, root, r.values)
			case own && !strings.HasPrefix(name, "go:itab.") && symkind.IsText(t.Kind):
				r.store(rel.SymName, root, r.values) // of a closure
			case own && symkind.IsText(t.Kind), !own && strings.HasPrefix(name, "go:itab."):
				r.store(rel.SymName, root, r.methods)
			default:
				if !own && strings.Contains(name, "..dict.") && !strings.Contains(rel.SymName, "..dict.") && !strings.HasPrefix(rel.SymName, "go:") {
					r.leaves(rel.SymName) // a method that generic code calls
				}
				todo = append(todo, rel.SymName)
			}
		}
	}
}

// boxed notes the methods of a type of which an interface has a value, and of
// those in it: who prints a slice calls the methods of its elements.
func (r *reach) boxed(typ, root string) {
	sym := r.code[typ]
	if sym == nil || r.types[typ] {
		return
	}
	r.types[typ] = true
	for _, m := range r.code.methods(typ) {
		r.store(m, root, r.methods)
	}
	for _, rel := range sym.Reloc {
		if strings.HasPrefix(rel.SymName, "type:") {
			r.boxed(rel.SymName, root)
		}
	}
}

// leaves notes that f, which is not in the code, may be called.
func (r *reach) leaves(f string) {
	if !r.outside[f] {
		r.outside[f] = true
		r.calls.add(callsBack(f))
	}
}

// store notes that there is a value of f. in is r.values or r.methods.
func (r *reach) store(f, root string, in map[string]bool) {
	in[f] = true
	if _, ok := r.by[f]; !ok && r.stored[f] == "" {
		r.stored[f] = root
	}
}

func isCall(typ int) bool {
	return typ == reloctype.R_CALL || typ == reloctype.R_CALLARM || typ == reloctype.R_CALLARM64
}

// symbolPackage splits the name of a function or variable into the symbol prefix
// of its package and the rest.
func symbolPackage(name string) (pkg, rest string) {
	// The path of a package can have dots, but those in its last element are
	// escaped. Types in brackets or parentheses have paths of their own.
	end := len(name)
	if i := strings.IndexAny(name, "[("); i >= 0 {
		end = i
	}
	i := strings.LastIndexByte(name[:end], '/') + 1
	j := strings.IndexByte(name[i:], '.')
	if j < 0 {
		return "", name
	}
	return name[:i+j], name[i+j+1:]
}

// matches reports whether name is in list, in which a name can end in * for any
// that start so.
func matches(list []string, name string) bool {
	return slices.ContainsFunc(list, func(k string) bool {
		start, more := strings.CutSuffix(k, "*")
		return k == name || more && strings.HasPrefix(name, start)
	})
}

// callsBack returns what a function outside the packages that are looked at may
// call of what it is given, or of what others were given before.
func callsBack(name string) callees {
	pkg, f := symbolPackage(name)
	switch {
	case pkg == "runtime":
		// The others work on memory. These run a function later, or at once.
		return callees{any: matches([]string{"newproc*", "deferproc*", "deferrange*", "SetFinalizer", "AddCleanup*"}, f)}
	case strings.HasPrefix(pkg, "internal/runtime/"), pkg == "internal/bytealg", pkg == "", strings.HasPrefix(name, "type:"), strings.HasPrefix(name, "gcWriteBarrier"):
		return callees{}
	}
	if known, calls := builds(name); known {
		return calls
	}
	if matches(keepers[pkg], f) {
		return callees{}
	}
	if matches(noFuncs, pkg) && !matches(withFuncs, f) && !slices.Contains([]string{"crypto/tls", "encoding/xml"}, pkg) {
		return callees{all: true} // it may be given an interface
	}
	if (pkg == "flag" || pkg == "github.com/spf13/pflag") && matches(flagKinds, strings.TrimPrefix(f, "(*FlagSet).")) {
		return callees{}
	}
	if pkg == "github.com/prometheus/client_golang/prometheus" && !strings.Contains(f, "Gather") {
		// It asks a collector what it collects when that is registered.
		return callees{methods: []string{"Describe", "Collect", "Register", "MustRegister"}}
	}
	return callees{any: true}
}

// flagKinds are what the names of the functions that define a flag start with.
// Var, which calls a method of the flag's value, is not among them.
var flagKinds = []string{"Bool*", "Count*", "Duration*", "Float*", "Int*", "String*", "Uint*"}

// noFuncs are packages that never call a function value they get, also not one in
// a struct, but for the functions in withFuncs.
var (
	noFuncs = []string{"bufio", "compress/*", "context", "crypto*", "database/sql", "embed", "encoding*", "errors", "hash*", "html", "io", "io/fs", "log", "math/rand*", "mime*",
		"os", "sync", "sync/atomic", "time", "unicode*", "golang.org/x/text/language", "golang.org/x/text/message"}
	withFuncs = []string{"AfterFunc", "WithCancel*", "(*Once).Do", "Once*", "(*Pool).*", "(*WaitGroup).Go", "(*Map).Range", "WalkDir", "(*Scanner).*", "VisitAll", "(*Conn).Raw", "(*WordDecoder).*"}
)

// keepers are functions that keep the functions they are given for later. Init
// functions call them to register something, or to set it up.
var keepers = map[string][]string{
	"database/sql": {"Register"},
	"encoding/gob": {"Register*"},
	"expvar":       {"NewInt", "NewFloat", "NewMap", "NewString"},
	"image":        {"RegisterFormat"},
	"log/slog":     {"New", "NewTextHandler", "NewJSONHandler"},
	"net/http":     {"HandleFunc", "Handle", "NewServeMux", "(*ServeMux).Handle*", "StripPrefix"},
	"os/signal":    {"Notify"},
	"sync":         {"(*Mutex).*", "(*RWMutex).*"},

	"github.com/spf13/cobra": {"(*Command).AddCommand", "(*Command).AddGroup", "(*Command).Flags", "(*Command).PersistentFlags", "(*Command).LocalFlags",
		"(*Command).Mark*", "(*Command).RegisterFlagCompletionFunc", "(*Command).Set*", "MinimumNArgs", "MaximumNArgs", "ExactArgs", "RangeArgs", "MatchAll"},
	"github.com/prometheus/client_golang/prometheus/promauto": {"New*"},
	"github.com/urfave/cli/v2":                                {"NewStringSlice", "NewIntSlice"},
	"github.com/urfave/cli/v2/altsrc":                         {"New*Flag"},
}
