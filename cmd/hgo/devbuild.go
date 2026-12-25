package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/hamdiwanis/hotgraft"
	"github.com/hamdiwanis/hotgraft/internal/build"
)

const hotgraftModule = "github.com/hamdiwanis/hotgraft"

// devBuild describes how to add the agent to a program's dev build without
// touching the program: an overlay adds a file importing the agent to the
// main package, and when the program's module does not require hotgraft, a
// copy of its go.mod (passed with -modfile) requires it from a local copy of
// the agent's source. Flags go to every go build and go list for the program,
// so patches are compiled against exactly what the program was built from.
//
// In a go.work workspace, where -modfile is not allowed, a copy of go.work
// (passed with GOWORK) adds the agent's module instead. So does a module
// whose go line is older than the agent's: requiring the agent would raise
// its go line, and with it the language rules its code is compiled with
// (loop variables are per-iteration from Go 1.22), while in a workspace each
// module keeps its own.
//
// With vendored dependencies it is also a workspace, since vendor/modules.txt
// must list whatever go.mod requires: the go command takes a workspace's
// dependencies from the vendor folder next to its go.work, so the copy gets
// one that leads to the program's.
//
// A program that imports hotgraft's package reload requires the module itself,
// in whatever version. The local copy takes the place of that everywhere, a
// replacement or a vendored copy included: the program and the agent must use
// the same package, and it has to fit the hgo that runs.
type devBuild struct {
	Flags    []string // for go build and go list
	Env      []string // for every go command (GOWORK)
	modFiles []string // the program's files this was made from
	modStamp string
}

// changed reports whether the program's go.mod or go.work, or what belongs to
// it, was edited since.
func (b *devBuild) changed() bool { return build.Stamp(b.modFiles) != b.modStamp }

// devOptions are go build flags the user passed to hgo run.
type devOptions struct {
	Tags string // -tags
}

func prepareDevBuild(goBin, dir string, opts devOptions) (*devBuild, error) {
	// With a default.pgo in the main package, the go command compiles every
	// package for that program anew. A package listed on its own would seem to
	// have other dependencies than the program was linked from. Without
	// inlining there is little to optimize anyway.
	base := []string{"-pgo=off"}
	if opts.Tags != "" {
		base = append(base, "-tags="+opts.Tags)
	}
	out, err := goOutput(goBin, dir, nil, append(append([]string{"list"}, base...), "-f", "{{.Name}}\t{{.Dir}}\t{{with .Module}}{{.Path}}\t{{.GoMod}}\t{{.GoVersion}}{{end}}", ".")...)
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSpace(out), "\t")
	if len(f) < 2 || f[0] != "main" {
		return nil, fmt.Errorf("%s is not a main package", dir)
	}
	pkgDir := f[1]
	var modPath, goMod, goVersion string
	if len(f) >= 4 {
		modPath, goMod = f[2], f[3]
	}
	if len(f) >= 5 {
		goVersion = f[4]
	}

	// One work directory per program, so the paths (and the build caches keyed
	// by them) are the same from run to run.
	cache, err := build.CacheDir()
	if err != nil {
		return nil, err
	}
	h := sha256.Sum256([]byte(pkgDir))
	work := filepath.Join(cache, "dev-"+hex.EncodeToString(h[:8]))
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	agentFile := filepath.Join(work, "hgo_agent.go")
	if err := os.WriteFile(agentFile, []byte("package main\n\nimport _ \""+agentPkg+"\"\n"), 0o600); err != nil {
		return nil, err
	}
	overlay, err := json.Marshal(map[string]any{"Replace": map[string]string{
		filepath.Join(pkgDir, "zz_hgo_agent.go"): agentFile,
	}})
	if err != nil {
		return nil, err
	}
	overlayFile := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o600); err != nil {
		return nil, err
	}
	b := &devBuild{Flags: append(base, "-overlay="+overlayFile)}

	if modPath == hotgraftModule {
		return b, nil // hotgraft's own examples: the agent is in the module
	}
	if goMod == "" {
		return nil, fmt.Errorf("%s is not in a module (no go.mod)", dir)
	}
	src, err := extractSource()
	if err != nil {
		return nil, err
	}
	gowork, err := goOutput(goBin, dir, nil, "env", "GOWORK")
	if err != nil {
		return nil, err
	}
	if gowork = strings.TrimSpace(gowork); gowork == "off" {
		gowork = ""
	}
	sum := strings.TrimSuffix(goMod, ".mod") + ".sum"
	b.modFiles = []string{goMod, sum}
	if gowork != "" {
		b.modFiles = append(b.modFiles, gowork, gowork+".sum")
	}
	b.modStamp = build.Stamp(b.modFiles)

	vendor, err := vendorDir(goBin, dir, goMod, goVersion, gowork)
	if err != nil {
		return nil, err
	}
	if gowork != "" || vendor != "" || goVersion != "" && versionLess(goVersion, agentGoVersion) {
		dst := filepath.Join(work, "go.work")
		replaced := map[string]bool{}
		if gowork != "" {
			replaced, err = workspaceCopy(goBin, dir, gowork, src, dst)
		} else {
			err = moduleWorkspace(goBin, dir, filepath.Dir(goMod), goVersion, src, dst)
		}
		if err == nil {
			err = vendorWorkspace(vendor, filepath.Join(work, "vendor"), replaced)
		}
		if err != nil {
			return nil, fmt.Errorf("workspace: %w", err)
		}
		b.Env = []string{"GOWORK=" + dst}
		return b, nil
	}
	mod := filepath.Join(work, "go.mod")
	if err := copyFile(goMod, mod); err != nil {
		return nil, err
	}
	if sum, err := os.ReadFile(sum); err == nil {
		if err := os.WriteFile(filepath.Join(work, "go.sum"), sum, 0o644); err != nil {
			return nil, err
		}
	}
	if _, err := goOutput(goBin, dir, nil, "mod", "edit", "-modfile="+mod,
		"-require="+hotgraftModule+"@v0.0.0", "-replace="+hotgraftModule+"="+src); err != nil {
		return nil, err
	}
	// -mod=mod lets the go command complete go.sum in the copy if hotgraft's
	// own requirements are new to this module.
	b.Flags = append(b.Flags, "-modfile="+mod, "-mod=mod")
	return b, nil
}

// extractSource writes the embedded agent source to the cache, once per
// version of it, and returns its directory. What is there gets built into
// the program, so a folder from an earlier run is used only if it holds
// exactly that source.
func extractSource() (string, error) {
	files := map[string][]byte{}
	h := sha256.New()
	err := fs.WalkDir(hotgraft.Source, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		files[p], err = fs.ReadFile(hotgraft.Source, p)
		h.Write([]byte(p + "\x00"))
		h.Write(files[p])
		return err
	})
	if err != nil {
		return "", err
	}
	cache, err := build.CacheDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cache, "src-"+hex.EncodeToString(h.Sum(nil)[:8]))
	if holds(dir, files) {
		return dir, nil
	}
	tmp, err := os.MkdirTemp(cache, "src-tmp-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	src := filepath.Join(tmp, "src")
	for p, data := range files {
		p = filepath.Join(src, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return "", err
		}
		if err := os.WriteFile(p, data, 0o600); err != nil {
			return "", err
		}
	}
	for i := range 3 {
		// Another hgo may be first, and build from the folder already: only
		// one with something else in it is moved out of the way.
		if err = os.Rename(src, dir); err == nil || holds(dir, files) {
			return dir, nil
		}
		_ = os.Rename(dir, filepath.Join(tmp, fmt.Sprintf("old-%d", i)))
	}
	return "", err
}

// holds reports whether dir holds files and nothing else.
func holds(dir string, files map[string][]byte) bool {
	n := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		want, ok := files[filepath.ToSlash(rel)]
		if !ok || !d.Type().IsRegular() {
			return fs.ErrExist
		}
		got, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, want) {
			return fs.ErrInvalid
		}
		n++
		return nil
	})
	return err == nil && n == len(files)
}

// checkGoflags refuses settings in GOFLAGS that make the compiler add
// instrumentation. The program would have it and patches would not; with the
// race detector's pointer checks, already loading a patch ends the program.
func checkGoflags(goBin, dir string) error {
	flags, err := goOutput(goBin, dir, nil, "env", "GOFLAGS") // also what go env -w set
	if err != nil {
		return err
	}
	on := map[string]bool{}
	for _, f := range strings.Fields(flags) {
		name, value, _ := strings.Cut(strings.TrimLeft(strings.Trim(f, `'"`), "-"), "=")
		set, err := strconv.ParseBool(value)
		on[name] = err != nil || set // -race alone is -race=true
	}
	for _, name := range []string{"race", "msan", "asan", "cover"} {
		if on[name] {
			return fmt.Errorf("GOFLAGS has -%s, which is not supported: patches would not be instrumented; run hgo without it", name)
		}
	}
	return nil
}

// vendorDir returns the vendor folder that the go command takes the program's
// dependencies from, or "" if it uses none. The rules are those of cmd/go for
// a missing -mod flag. goVersion is go.mod's go line; gowork is the workspace
// file, if any.
func vendorDir(goBin, dir, goMod, goVersion, gowork string) (string, error) {
	vendor := filepath.Join(filepath.Dir(goMod), "vendor")
	if gowork != "" {
		vendor = filepath.Join(filepath.Dir(gowork), "vendor")
	}
	if fi, err := os.Stat(vendor); err != nil || !fi.IsDir() {
		return "", nil
	}
	flags, err := goOutput(goBin, dir, nil, "env", "GOFLAGS")
	if err != nil {
		return "", err
	}
	mode := ""
	for _, f := range strings.Fields(flags) {
		if m, ok := strings.CutPrefix(strings.TrimLeft(f, "-"), "mod="); ok {
			mode = m
		}
	}
	if mode == "" {
		// A vendor folder made for the other mode is not used.
		data, _ := os.ReadFile(filepath.Join(vendor, "modules.txt"))
		if forWorkspace(data) == (gowork != "") && (gowork != "" || goVersion != "" && !versionLess(goVersion, "1.14")) {
			mode = "vendor"
		}
	}
	if mode == "vendor" {
		return vendor, nil
	}
	return "", nil
}

// forWorkspace reports whether modulesTxt, vendor/modules.txt, was made for a
// workspace: its first line says so.
func forWorkspace(modulesTxt []byte) bool {
	first, _, _ := strings.Cut(string(modulesTxt), "\n")
	notes, ok := strings.CutPrefix(first, "## ")
	return ok && slices.ContainsFunc(strings.Split(notes, ";"), func(n string) bool { return strings.TrimSpace(n) == "workspace" })
}

// vendorWorkspace makes dst, the vendor folder of the workspace file next to
// it, lead to the packages in vendor; without a vendor folder it removes dst.
// The go command compares modules.txt with the go.mod files, so in the copy
// the folders of replaced modules are as it writes them for that workspace.
// inWork are the modules the workspace file itself replaces. hotgraft's own
// module, if it is vendored, is left out: the workspace has it from elsewhere.
func vendorWorkspace(vendor, dst string, inWork map[string]bool) error {
	if err := os.RemoveAll(dst); err != nil || vendor == "" {
		return err
	}
	data, err := os.ReadFile(filepath.Join(vendor, "modules.txt"))
	if err != nil {
		return err
	}
	lines := strings.Split(string(data), "\n")
	lines = slices.DeleteFunc(lines, func(l string) bool { return strings.HasPrefix(l, "# "+hotgraftModule+" => ") })
	for i, l := range lines {
		// # path [version] => ./folder
		mod, to, ok := strings.Cut(l, " => ")
		if ok && strings.HasPrefix(mod, "# "+hotgraftModule+" ") {
			lines[i] = mod // a module of the workspace is not replaced
			continue
		}
		if !ok || !strings.HasPrefix(mod, "# ") || strings.Contains(to, " ") || filepath.IsAbs(to) {
			continue
		}
		path, version, _ := strings.Cut(strings.TrimPrefix(mod, "# "), " ")
		to = filepath.Join(filepath.Dir(vendor), to)
		if !inWork[path] && !inWork[path+"@"+version] {
			if rel, err := filepath.Rel(filepath.Dir(dst), to); err == nil {
				to = rel
			}
		}
		lines[i] = mod + " => " + filepath.ToSlash(to)
	}
	if !forWorkspace(data) {
		lines = append([]string{"## workspace"}, lines...)
	}
	if err := os.Mkdir(dst, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dst, "modules.txt"), []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		return err
	}
	return linkFolders(vendor, dst, hotgraftModule)
}

// linkFolders makes the folders in src appear in dst, except the one with the
// slash-separated path except.
func linkFolders(src, dst, except string) error {
	ents, err := os.ReadDir(src)
	if err != nil {
		return err
	}
	first, rest, deeper := strings.Cut(except, "/")
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		from, to := filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())
		if e.Name() == first {
			if _, err := os.Stat(filepath.Join(from, filepath.FromSlash(rest))); err == nil {
				if !deeper {
					continue
				}
				if err := errors.Join(os.Mkdir(to, 0o700), linkFolders(from, to, rest)); err != nil {
					return err
				}
				continue
			}
		}
		if err := os.Symlink(from, to); err != nil {
			// Windows allows links only in developer mode.
			if err := os.CopyFS(to, os.DirFS(from)); err != nil {
				return err
			}
		}
	}
	return nil
}

// goOutput runs the go command in dir and returns its standard output.
func goOutput(goBin, dir string, env []string, args ...string) (string, error) {
	c := exec.Command(goBin, args...)
	c.Dir = dir
	if env != nil {
		c.Env = append(os.Environ(), env...)
	}
	var stderr strings.Builder
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return "", &build.CmdError{Cmd: "go " + args[0], Err: err, Stderr: stderr.String(), Dir: dir}
	}
	return string(out), nil
}

// workspaceCopy writes a copy of the workspace file work to dst with every
// path made absolute and the agent's module (src) added, for GOWORK. It
// returns the modules it replaces with folders ("path" or "path@version").
func workspaceCopy(goBin, dir, work, src, dst string) (map[string]bool, error) {
	if err := copyFile(work, dst); err != nil {
		return nil, err
	}
	if sum, err := os.ReadFile(work + ".sum"); err == nil {
		if err := os.WriteFile(dst+".sum", sum, 0o644); err != nil {
			return nil, err
		}
	}
	js, err := goOutput(goBin, dir, nil, "work", "edit", "-json", dst)
	if err != nil {
		return nil, err
	}
	var w struct {
		Go      string
		Use     []struct{ DiskPath string }
		Replace []struct {
			Old struct{ Path, Version string }
			New struct{ Path, Version string }
		}
	}
	if err := json.Unmarshal([]byte(js), &w); err != nil {
		return nil, err
	}
	root := filepath.Dir(work)
	abs := func(p string) string {
		if filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(root, p)
	}
	args := []string{"work", "edit"}
	for _, u := range w.Use {
		if modulePath(filepath.Join(abs(u.DiskPath), "go.mod")) == hotgraftModule {
			args = append(args, "-dropuse="+u.DiskPath) // src has its place
			continue
		}
		if !filepath.IsAbs(u.DiskPath) {
			args = append(args, "-dropuse="+u.DiskPath, "-use="+abs(u.DiskPath))
		}
	}
	replaced := map[string]bool{}
	for _, r := range w.Replace {
		old := r.Old.Path
		if r.Old.Version != "" {
			old += "@" + r.Old.Version
		}
		if r.Old.Path == hotgraftModule {
			args = append(args, "-dropreplace="+old) // src is not to be replaced
			continue
		}
		if r.New.Version == "" && !filepath.IsAbs(r.New.Path) && (strings.HasPrefix(r.New.Path, ".") || strings.HasPrefix(r.New.Path, "/")) {
			replaced[old] = true
			args = append(args, "-dropreplace="+old, "-replace="+old+"="+abs(r.New.Path))
		}
	}
	args = append(args, "-use="+src)
	// The agent's module needs a go line at least as new as its own.
	if w.Go != "" && versionLess(w.Go, agentGoVersion) {
		args = append(args, "-go="+agentGoVersion)
	}
	if _, err := goOutput(goBin, dir, nil, append(args, dst)...); err != nil {
		return nil, err
	}
	return replaced, nil
}

// modulePath returns the path of the module with the file goMod, or "".
func modulePath(goMod string) string {
	data, _ := os.ReadFile(goMod)
	for l := range strings.Lines(string(data)) {
		l, _, _ = strings.Cut(l, "//")
		if f := strings.Fields(l); len(f) == 2 && f[0] == "module" {
			return strings.Trim(f[1], "\"`")
		}
	}
	return ""
}

// agentGoVersion is the go line of hotgraft's go.mod.
const agentGoVersion = "1.25"

// moduleWorkspace writes a workspace file at dst that uses the program's
// module (in modDir, with go line goVersion) and the agent's (src), for
// GOWORK.
func moduleWorkspace(goBin, dir, modDir, goVersion, src, dst string) error {
	if goVersion == "" || versionLess(goVersion, agentGoVersion) {
		goVersion = agentGoVersion
	}
	if err := os.WriteFile(dst, []byte("go "+goVersion+"\n"), 0o600); err != nil {
		return err
	}
	if _, err := goOutput(goBin, dir, nil, "work", "edit", "-use="+modDir, "-use="+src, dst); err != nil {
		return err
	}
	sum, err := os.ReadFile(filepath.Join(modDir, "go.sum"))
	if err != nil {
		return os.RemoveAll(dst + ".sum")
	}
	return os.WriteFile(dst+".sum", sum, 0o600)
}

// versionLess compares two go versions of the form 1.N[.M].
func versionLess(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) && i < len(pb); i++ {
		var x, y int
		fmt.Sscan(pa[i], &x)
		fmt.Sscan(pb[i], &y)
		if x != y {
			return x < y
		}
	}
	return len(pa) < len(pb)
}
