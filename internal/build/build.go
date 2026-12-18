// Package build compiles one Go package into an object file that the agent
// can load.
package build

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

// Result describes a compiled patch object.
type Result struct {
	Object     string        // path of the .o file
	PkgPath    string        // symbol prefix: "main" or the import path
	ImportPath string        // import path of the package
	Cached     bool          // package info and importcfg came from the cache
	ListTime   time.Duration // time spent in go list (0 when cached)
	Compile    time.Duration // time spent in go tool compile
	ImportCfg  string        // importcfg: the archive of every dependency
}

// cacheVersion is part of every cache key; bump it when what is cached changes.
const cacheVersion = "4" // 2: archives built with -gcflags=all=-l, like the host; 3: embedcfg; 4: -lang

// pkgInfo is what go list tells us about a package. It stays valid while the
// package's set of files and imports does not change.
type pkgInfo struct {
	ImportPath string   `json:"import_path"`
	Name       string   `json:"name"`
	Dir        string   `json:"dir"`
	GoFiles    []string `json:"go_files"`
	AllFiles   []string `json:"all_files"` // GoFiles plus files excluded by build constraints
	Imports    []string `json:"imports"`
	ImportCfg  string   `json:"importcfg"`
	EmbedCfg   string   `json:"embedcfg,omitempty"` // for //go:embed, as go build writes it
	Lang       string   `json:"lang,omitempty"`     // the module's language version (-lang), as go build passes it
}

// Builder compiles packages with one toolchain and caches go list results in
// memory and under the user cache dir.
type Builder struct {
	Go string // go command; must be the toolchain the program was built with
	// ListFlags are the build flags the program was built with besides the
	// compiler's (-overlay, -modfile, ...): go list needs them to report the
	// same packages and archives.
	ListFlags []string
	mu        sync.Mutex
	cache     map[string]*pkgInfo
}

// Compile compiles the package in dir into outDir.
func (b *Builder) Compile(dir, outDir string) (*Result, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	res := &Result{}
	info := b.lookup(abs)
	if info != nil {
		res.Cached = true
	} else {
		t0 := time.Now()
		if info, err = b.list(abs); err != nil {
			return nil, err
		}
		res.ListTime = time.Since(t0)
		b.store(abs, info)
	}
	res.ImportPath = info.ImportPath
	res.ImportCfg = info.ImportCfg
	res.PkgPath = info.ImportPath
	if info.Name == "main" {
		res.PkgPath = "main"
	}

	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	res.Object = filepath.Join(outDir, strings.ReplaceAll(info.ImportPath, "/", "_")+".o")
	// -l matches the host's dev build: with inlining on, a changed function
	// would be copied into its callers and they would look changed too.
	args := []string{"tool", "compile", "-p", res.PkgPath, "-l", "-importcfg", info.ImportCfg, "-o", res.Object}
	if info.EmbedCfg != "" {
		args = append(args, "-embedcfg", info.EmbedCfg)
	}
	if info.Lang != "" {
		args = append(args, "-lang="+info.Lang) // same language rules (loop variables, ...) as the build
	}
	args = append(args, fmt.Sprintf("-c=%d", min(runtime.GOMAXPROCS(0), 8)))
	for _, f := range info.GoFiles {
		args = append(args, filepath.Join(info.Dir, f))
	}
	t0 := time.Now()
	c := exec.Command(b.Go, args...)
	c.Dir = abs
	if out, err := c.CombinedOutput(); err != nil {
		// Show the compiler's messages, as go build would, not the command.
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("compile errors:\n%s", relPaths(msg, abs))
	}
	res.Compile = time.Since(t0)
	return res, nil
}

// lookup returns cached info for dir if the package still has the same files
// and imports.
func (b *Builder) lookup(dir string) *pkgInfo {
	b.mu.Lock()
	info := b.cache[dir]
	b.mu.Unlock()
	if info == nil {
		data, err := os.ReadFile(b.cachePath(dir))
		if err != nil || json.Unmarshal(data, &info) != nil {
			return nil
		}
	}
	if _, err := os.Stat(info.ImportCfg); err != nil {
		return nil
	}
	files, err := goSources(dir)
	if err != nil || !slices.Equal(files, info.AllFiles) {
		return nil
	}
	imports, err := parseImports(dir, info.GoFiles)
	if err != nil || !slices.Equal(imports, info.Imports) {
		return nil
	}
	return info
}

func (b *Builder) store(dir string, info *pkgInfo) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cache == nil {
		b.cache = map[string]*pkgInfo{}
	}
	b.cache[dir] = info
	if data, err := json.Marshal(info); err == nil {
		_ = os.WriteFile(b.cachePath(dir), data, 0o644)
	}
}

func (b *Builder) cacheDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	d = filepath.Join(d, "hotgraft")
	_ = os.MkdirAll(d, 0o755)
	return d
}

func (b *Builder) cachePath(dir string) string {
	h := sha256.Sum256([]byte(cacheVersion + "\x00" + b.Go + "\x00" + strings.Join(b.ListFlags, " ") + "\x00" + dir))
	return filepath.Join(b.cacheDir(), "pkg-"+hex.EncodeToString(h[:8])+".json")
}

// list runs go list twice: once for the package, once for the export data of
// its dependencies (which builds them if needed).
func (b *Builder) list(dir string) (*pkgInfo, error) {
	out, err := run(dir, b.Go, append(append([]string{"list"}, b.ListFlags...), "-json=ImportPath,Name,Dir,GoFiles,IgnoredGoFiles,Imports,EmbedPatterns,EmbedFiles,Module", ".")...)
	if err != nil {
		return nil, err
	}
	var p struct {
		ImportPath, Name, Dir     string
		GoFiles, IgnoredGoFiles   []string
		Imports                   []string
		EmbedPatterns, EmbedFiles []string
		Module                    *struct{ GoVersion string }
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		return nil, fmt.Errorf("build: parse go list: %w", err)
	}
	// Same compiler flags as the host's dev build, so these are the very
	// archives the host was linked from: patches may load code from them.
	cfg, err := run(dir, b.Go, append(append([]string{"list"}, b.ListFlags...), "-export", "-deps", "-gcflags=all=-l",
		"-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", ".")...)
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, l := range strings.Split(cfg, "\n") {
		if l != "" && !strings.HasPrefix(l, "packagefile "+p.ImportPath+"=") {
			lines = append(lines, l)
		}
	}
	h := sha256.Sum256([]byte(cacheVersion + "\x00" + b.Go + "\x00" + strings.Join(b.ListFlags, " ") + "\x00" + dir))
	cfgPath := filepath.Join(b.cacheDir(), "importcfg-"+hex.EncodeToString(h[:8]))
	if err := os.WriteFile(cfgPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return nil, err
	}

	// Files that exist only in an -overlay (hgo's agent import) are not
	// compiled into patches: they never change, and patches need not import
	// the agent.
	p.GoFiles = slices.DeleteFunc(p.GoFiles, func(f string) bool {
		_, err := os.Stat(filepath.Join(p.Dir, f))
		return err != nil
	})
	all := append(slices.Clone(p.GoFiles), p.IgnoredGoFiles...)
	slices.Sort(all)
	imports, err := parseImports(p.Dir, p.GoFiles)
	if err != nil {
		return nil, err
	}
	info := &pkgInfo{ImportPath: p.ImportPath, Name: p.Name, Dir: p.Dir, GoFiles: p.GoFiles,
		AllFiles: all, Imports: imports, ImportCfg: cfgPath}
	if p.Module != nil {
		info.Lang = langVersion(p.Module.GoVersion)
	}
	if len(p.EmbedPatterns) > 0 {
		cfg, err := embedConfig(p.Dir, p.EmbedPatterns, p.EmbedFiles)
		if err != nil {
			return nil, err
		}
		info.EmbedCfg = filepath.Join(b.cacheDir(), "embedcfg-"+hex.EncodeToString(h[:8]))
		if err := os.WriteFile(info.EmbedCfg, cfg, 0o644); err != nil {
			return nil, err
		}
	}
	return info, nil
}

// goSources lists the non-test .go files in dir, sorted.
func goSources(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range ents {
		n := e.Name()
		if !e.IsDir() && strings.HasSuffix(n, ".go") && !strings.HasSuffix(n, "_test.go") {
			files = append(files, n)
		}
	}
	slices.Sort(files)
	return files, nil
}

// parseImports returns the sorted, de-duplicated import paths of files.
func parseImports(dir string, files []string) ([]string, error) {
	fset := token.NewFileSet()
	var imports []string
	for _, f := range files {
		af, err := parser.ParseFile(fset, filepath.Join(dir, f), nil, parser.ImportsOnly)
		if err != nil {
			return nil, err
		}
		for _, imp := range af.Imports {
			imports = append(imports, strings.Trim(imp.Path.Value, `"`))
		}
	}
	slices.Sort(imports)
	return slices.Compact(imports), nil
}

func run(dir, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, errb.String())
	}
	return out.String(), nil
}

// PackageFiles parses an importcfg into import path -> archive path.
func PackageFiles(importcfg string) (map[string]string, error) {
	data, err := os.ReadFile(importcfg)
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for _, l := range strings.Split(string(data), "\n") {
		if rest, ok := strings.CutPrefix(l, "packagefile "); ok {
			if pkg, file, ok := strings.Cut(rest, "="); ok {
				m[pkg] = file
			}
		}
	}
	return m, nil
}

// SymbolPackage returns the import path of the package that defines a
// linker symbol: "crypto/sha1.(*digest).Write" -> "crypto/sha1",
// "type:strings.Builder" -> "strings". It returns "" for symbols that belong
// to no package (go:string.*, runtime-generated type helpers).
func SymbolPackage(sym string) string {
	sym = strings.TrimPrefix(sym, "type:")
	if strings.HasPrefix(sym, "go:") || strings.HasPrefix(sym, "type:") {
		return ""
	}
	// The package path ends at the first '.' after its last '/'. Only look
	// before any '[' or '(': generic arguments and receivers hold paths too.
	end := len(sym)
	if i := strings.IndexAny(sym, "[("); i >= 0 {
		end = i
	}
	start := strings.LastIndexByte(sym[:end], '/') + 1
	i := strings.IndexByte(sym[start:], '.')
	if i <= 0 {
		return ""
	}
	return sym[:start+i]
}

// relPaths shortens absolute file paths under dir in compiler output.
func relPaths(msg, dir string) string {
	return strings.ReplaceAll(msg, dir+string(filepath.Separator), "")
}

// embedConfig builds the -embedcfg file go build gives the compiler for
// //go:embed: each pattern with the files it matches, and each file's path.
// go list reports the patterns and the final file list (after its rules on
// hidden files, modules and symlinks); the pattern-to-files map is rebuilt
// from them.
func embedConfig(dir string, patterns, files []string) ([]byte, error) {
	cfg := struct {
		Patterns map[string][]string
		Files    map[string]string
	}{map[string][]string{}, map[string]string{}}
	for _, f := range files {
		cfg.Files[f] = filepath.Join(dir, f)
	}
	for _, pat := range patterns {
		glob := strings.TrimPrefix(pat, "all:")
		matches, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(glob)))
		if err != nil {
			return nil, fmt.Errorf("embed pattern %q: %w", pat, err)
		}
		var list []string
		for _, m := range matches {
			rel, err := filepath.Rel(dir, m)
			if err != nil {
				return nil, err
			}
			rel = filepath.ToSlash(rel)
			for _, f := range files {
				if f == rel || strings.HasPrefix(f, rel+"/") {
					list = append(list, f)
				}
			}
		}
		slices.Sort(list)
		cfg.Patterns[pat] = slices.Compact(list)
	}
	return json.MarshalIndent(cfg, "", "\t")
}

// langVersion turns a go.mod go version ("1.21", "1.22.3", "1.27rc1") into
// the compiler's -lang value ("go1.21"), as go build does.
func langVersion(v string) string {
	if v == "" {
		return ""
	}
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return "go" + v
	}
	minor := parts[1]
	if i := strings.IndexFunc(minor, func(r rune) bool { return r < '0' || r > '9' }); i >= 0 {
		minor = minor[:i]
	}
	return "go" + parts[0] + "." + minor
}
