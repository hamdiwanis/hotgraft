package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/hamdiwanis/hotgraft"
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
type devBuild struct {
	Flags []string // for go build and go list
	Env   []string // for every go command (GOWORK)
}

// devOptions are go build flags the user passed to hgo run.
type devOptions struct {
	Tags string // -tags
}

func prepareDevBuild(goBin, dir string, opts devOptions) (*devBuild, error) {
	var base []string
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
	h := sha256.Sum256([]byte(pkgDir))
	work := filepath.Join(cacheDir(), "dev-"+hex.EncodeToString(h[:8]))
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, err
	}
	agentFile := filepath.Join(work, "hgo_agent.go")
	if err := os.WriteFile(agentFile, []byte("package main\n\nimport _ \""+hotgraftModule+"/agent\"\n"), 0o644); err != nil {
		return nil, err
	}
	overlay, _ := json.Marshal(map[string]any{"Replace": map[string]string{
		filepath.Join(pkgDir, "zz_hgo_agent.go"): agentFile,
	}})
	overlayFile := filepath.Join(work, "overlay.json")
	if err := os.WriteFile(overlayFile, overlay, 0o644); err != nil {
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
	if gowork = strings.TrimSpace(gowork); gowork != "" && gowork != "off" {
		w, err := workspaceCopy(goBin, dir, gowork, src, filepath.Join(work, "go.work"))
		if err != nil {
			return nil, fmt.Errorf("workspace: %w", err)
		}
		b.Env = []string{"GOWORK=" + w}
		return b, nil
	}
	if goVersion != "" && versionLess(goVersion, agentGoVersion) {
		w, err := moduleWorkspace(goBin, dir, filepath.Dir(goMod), src, filepath.Join(work, "go.work"))
		if err != nil {
			return nil, fmt.Errorf("workspace: %w", err)
		}
		b.Env = []string{"GOWORK=" + w}
		return b, nil
	}
	mod := filepath.Join(work, "go.mod")
	if err := copyFile(goMod, mod); err != nil {
		return nil, err
	}
	if sum, err := os.ReadFile(strings.TrimSuffix(goMod, ".mod") + ".sum"); err == nil {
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
// version of it, and returns its directory.
func extractSource() (string, error) {
	h := sha256.New()
	err := fs.WalkDir(hotgraft.Source, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(hotgraft.Source, p)
		h.Write([]byte(p + "\x00"))
		h.Write(data)
		return err
	})
	if err != nil {
		return "", err
	}
	dir := filepath.Join(cacheDir(), "src-"+hex.EncodeToString(h.Sum(nil)[:8]))
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return dir, nil
	}
	tmp, err := os.MkdirTemp(cacheDir(), "src-tmp-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	err = fs.WalkDir(hotgraft.Source, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(tmp, p), 0o755)
		}
		data, err := fs.ReadFile(hotgraft.Source, p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(tmp, p), data, 0o644)
	})
	if err != nil {
		return "", err
	}
	if err := os.Rename(tmp, dir); err != nil && !exists(dir) {
		return "", err
	}
	return dir, nil
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func cacheDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		d = os.TempDir()
	}
	d = filepath.Join(d, "hotgraft")
	_ = os.MkdirAll(d, 0o755)
	return d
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
		return "", fmt.Errorf("go %s: %v\n%s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return string(out), nil
}

// workspaceCopy writes a copy of the workspace file work to dst with every
// path made absolute and the agent's module (src) added, for GOWORK.
func workspaceCopy(goBin, dir, work, src, dst string) (string, error) {
	if err := copyFile(work, dst); err != nil {
		return "", err
	}
	if sum, err := os.ReadFile(work + ".sum"); err == nil {
		if err := os.WriteFile(dst+".sum", sum, 0o644); err != nil {
			return "", err
		}
	}
	js, err := goOutput(goBin, dir, nil, "work", "edit", "-json", dst)
	if err != nil {
		return "", err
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
		return "", err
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
		if !filepath.IsAbs(u.DiskPath) {
			args = append(args, "-dropuse="+u.DiskPath, "-use="+abs(u.DiskPath))
		}
	}
	for _, r := range w.Replace {
		if r.New.Version == "" && !filepath.IsAbs(r.New.Path) && (strings.HasPrefix(r.New.Path, ".") || strings.HasPrefix(r.New.Path, "/")) {
			old := r.Old.Path
			if r.Old.Version != "" {
				old += "@" + r.Old.Version
			}
			args = append(args, "-dropreplace="+old, "-replace="+old+"="+abs(r.New.Path))
		}
	}
	args = append(args, "-use="+src)
	// The agent's module needs a go line at least as new as its own.
	if w.Go != "" && versionLess(w.Go, agentGoVersion) {
		args = append(args, "-go="+agentGoVersion)
	}
	if _, err := goOutput(goBin, dir, nil, append(args, dst)...); err != nil {
		return "", err
	}
	return dst, nil
}

// agentGoVersion is the go line of hotgraft's go.mod.
const agentGoVersion = "1.25"

// moduleWorkspace writes a workspace file at dst that uses the program's
// module (in modDir) and the agent's (src), for GOWORK.
func moduleWorkspace(goBin, dir, modDir, src, dst string) (string, error) {
	content := "go " + agentGoVersion + "\n"
	if err := os.WriteFile(dst, []byte(content), 0o600); err != nil {
		return "", err
	}
	if _, err := goOutput(goBin, dir, nil, "work", "edit", "-use="+modDir, "-use="+src, dst); err != nil {
		return "", err
	}
	if sum, err := os.ReadFile(filepath.Join(modDir, "go.sum")); err == nil {
		if err := os.WriteFile(dst+".sum", sum, 0o600); err != nil {
			return "", err
		}
	}
	return dst, nil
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
