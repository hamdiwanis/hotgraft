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
type devBuild struct {
	Flags []string
}

func prepareDevBuild(goBin, dir string) (*devBuild, error) {
	out, err := goOutput(goBin, dir, nil, "list", "-f", "{{.Name}}\t{{.Dir}}\t{{with .Module}}{{.Path}}\t{{.GoMod}}{{end}}", ".")
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSpace(out), "\t")
	if len(f) < 2 || f[0] != "main" {
		return nil, fmt.Errorf("%s is not a main package", dir)
	}
	pkgDir := f[1]
	var modPath, goMod string
	if len(f) == 4 {
		modPath, goMod = f[2], f[3]
	}

	// One work directory per program, so the paths (and the build caches keyed
	// by them) are the same from run to run.
	h := sha256.Sum256([]byte(pkgDir))
	work := filepath.Join(cacheDir(), "dev-"+hex.EncodeToString(h[:8]))
	if err := os.MkdirAll(work, 0o755); err != nil {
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
	b := &devBuild{Flags: []string{"-overlay=" + overlayFile}}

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
	mod := filepath.Join(work, "go.mod")
	if err := copyFile(goMod, mod); err != nil {
		return nil, err
	}
	sum, _ := os.ReadFile(strings.TrimSuffix(goMod, ".mod") + ".sum")
	own, _ := fs.ReadFile(hotgraft.Source, "go.sum")
	if err := os.WriteFile(filepath.Join(work, "go.sum"), append(sum, own...), 0o644); err != nil {
		return nil, err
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
