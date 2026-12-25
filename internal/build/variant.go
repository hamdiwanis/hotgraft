package build

import (
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// variant compiles other sources of a package: run and out are those of its
// compile, names returns the flags for files that are copies in a folder, and
// sources the contents of those by name.
func variant(run func(out io.Writer, files []string, flags ...string) error, out string, names func(copies string) []string, sources func(copies string) (map[string][]byte, error), info *pkgInfo, overrides map[string]string) (string, error) {
	dir, err := os.MkdirTemp(out, "variant-")
	if err != nil {
		return "", err
	}
	importcfg := filepath.Join(dir, "importcfg")
	if err := writeImportCfg(importcfg, info, overrides); err != nil {
		return "", err
	}
	contents, err := sources(dir)
	if err != nil {
		return "", err
	}
	var files []string
	for f, src := range contents {
		c := filepath.Join(dir, path.Base(f))
		if err := os.WriteFile(c, src, 0o600); err != nil {
			return "", err
		}
		files = append(files, c)
	}
	slices.Sort(files)
	object := filepath.Join(dir, "variant.o")
	var msgs strings.Builder
	if err := run(&msgs, files, append(names(dir), "-importcfg", importcfg, "-o", object)...); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(msgs.String()))
	}
	return object, nil
}
