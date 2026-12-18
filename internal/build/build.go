// Package build compiles one Go package into an object file that the agent
// can load.
package build

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Result describes a compiled patch object.
type Result struct {
	Object     string // path of the .o file
	PkgPath    string // symbol prefix: "main" or the import path
	ImportPath string
}

// Compile compiles the package in dir with the toolchain goBin into outDir.
// It must be the same toolchain the running program was built with.
func Compile(goBin, dir, outDir string) (*Result, error) {
	info, err := run(dir, goBin, "list", "-f", "{{.ImportPath}}\t{{.Name}}\t{{.Dir}}\t{{join .GoFiles \"\\t\"}}", ".")
	if err != nil {
		return nil, err
	}
	fields := strings.Split(strings.TrimSpace(info), "\t")
	if len(fields) < 4 {
		return nil, fmt.Errorf("build: unexpected go list output %q", info)
	}
	importPath, name, pkgDir, files := fields[0], fields[1], fields[2], fields[3:]
	pkgPath := importPath
	if name == "main" {
		pkgPath = "main"
	}

	cfg, err := run(dir, goBin, "list", "-export", "-deps",
		"-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", ".")
	if err != nil {
		return nil, err
	}
	var lines []string
	for _, l := range strings.Split(cfg, "\n") {
		if l != "" && !strings.HasPrefix(l, "packagefile "+importPath+"=") {
			lines = append(lines, l)
		}
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return nil, err
	}
	cfgPath := filepath.Join(outDir, "importcfg")
	if err := os.WriteFile(cfgPath, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		return nil, err
	}

	obj := filepath.Join(outDir, strings.ReplaceAll(importPath, "/", "_")+".o")
	args := []string{"tool", "compile", "-p", pkgPath, "-importcfg", cfgPath, "-o", obj}
	for _, f := range files {
		args = append(args, filepath.Join(pkgDir, f))
	}
	if _, err := run(dir, goBin, args...); err != nil {
		return nil, err
	}
	return &Result{Object: obj, PkgPath: pkgPath, ImportPath: importPath}, nil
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
