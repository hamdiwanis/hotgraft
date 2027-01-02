//go:build unix

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// command runs a program and returns its standard output.
func command(dir string, name string, args ...string) (string, error) {
	c := exec.Command(name, args...)
	c.Dir = dir
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, tail(stderr.String(), 2000))
	}
	return string(out), nil
}

func tail(s string, n int) string {
	if len(s) > n {
		return "..." + s[len(s)-n:]
	}
	return s
}

// The checkouts of a project. Each has the files of the project's prepare.
var checkouts = []string{"default", "embeds", "fresh"}

// commits fetches the project and returns its newest commits on the main
// branch, the oldest first.
func (w *walk) commits() ([]string, error) {
	repo := filepath.Join(w.dir, "repo")
	if _, err := os.Stat(filepath.Join(repo, "HEAD")); err != nil {
		if err := os.MkdirAll(repo, 0o755); err != nil {
			return nil, err
		}
		if _, err := command(repo, "git", "init", "-q", "--bare"); err != nil {
			return nil, err
		}
	}
	if _, err := command(repo, "git", "cat-file", "-e", w.commit+"^{commit}"); err != nil {
		if _, err := command(repo, "git", "fetch", "-q", "--depth", "250", w.repo, w.commit); err != nil {
			return nil, err
		}
	}
	out, err := command(repo, "git", "rev-list", "--first-parent", "--reverse", w.commit)
	if err != nil {
		return nil, err
	}
	commits := strings.Fields(out)
	for _, c := range checkouts {
		dir := filepath.Join(w.dir, c)
		if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
			if _, err := command(repo, "git", "worktree", "add", "-q", "-f", "--detach", dir, commits[0]); err != nil {
				return nil, err
			}
		}
		if err := w.checkout(c, commits[0]); err != nil {
			return nil, err
		}
	}
	return commits, nil
}

// checkout brings one of the checkouts to commit. Only files that differ are
// written.
func (w *walk) checkout(name, commit string) error {
	dir := filepath.Join(w.dir, name)
	if _, err := command(dir, "git", "checkout", "-q", "-f", "--detach", commit); err != nil {
		return err
	}
	for file, text := range w.prepare {
		file = filepath.Join(dir, file)
		if _, err := os.Stat(file); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(file, []byte(text), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// step is a commit that changes the program, with those between it and the
// step before that don't.
type step struct {
	commit, subject, kind string
	lines                 int
}

// steps picks the last n commits that change the program, and one before.
func (w *walk) steps(commits []string, n int) ([]step, error) {
	dir := filepath.Join(w.dir, "fresh")
	var steps []step
	after, err := w.files(commits[len(commits)-1])
	if err != nil {
		return nil, fmt.Errorf("the newest commit: %w", err)
	}
	for i := len(commits) - 1; i > 0 && len(steps) < n; i-- {
		out, err := command(dir, "git", "diff", "--numstat", "--no-renames", commits[i-1], commits[i])
		if err != nil {
			return nil, err
		}
		changed := map[string]int{}
		maybe := false
		for l := range strings.Lines(out) {
			f := strings.SplitN(strings.TrimSpace(l), "\t", 3)
			add, _ := strconv.Atoi(f[0]) // "-" for a binary file
			del, _ := strconv.Atoi(f[1])
			changed[f[2]] = add + del
			// What the program has hardly ever changes with these alone.
			maybe = maybe || strings.HasSuffix(f[2], ".go") || filepath.Base(f[2]) == "go.mod" || after[f[2]]
		}
		if !maybe {
			continue
		}
		before, err := w.files(commits[i-1])
		if err != nil {
			// The commit before can't be built. Go on from here.
			fmt.Printf("%s: stopped at %s: %v\n", w.name, commits[i-1][:9], err)
			break
		}
		var code, embed, modules bool
		lines := 0
		for f, k := range changed {
			switch {
			case filepath.Base(f) == "go.mod" && (f == "go.mod" || before[filepath.Dir(f)+"/"]):
				modules = true
			case !before[f] && !after[f]:
				continue
			case strings.HasSuffix(f, ".go"):
				code = true
			default:
				embed = true
			}
			lines += k
		}
		kind := ""
		switch {
		case modules:
			kind = "modules"
		case code && embed:
			kind = "both"
		case code:
			kind = "code"
		case embed:
			kind = "embed"
		}
		after = before
		if kind == "" {
			continue
		}
		subject, err := command(dir, "git", "log", "-1", "--format=%s", commits[i])
		if err != nil {
			return nil, err
		}
		steps = append(steps, step{commits[i], strings.TrimSpace(subject), kind, lines})
		if len(steps) == n || i == 1 {
			break
		}
	}
	if len(steps) == 0 {
		return nil, fmt.Errorf("no commit changes the program")
	}
	first := steps[len(steps)-1].commit
	i := slices.Index(commits, first)
	steps = append(steps, step{commit: commits[i-1]})
	slices.Reverse(steps)
	return steps, nil
}

// files returns the files of the repository that the program is built from at
// commit: Go, assembly and C, and what it embeds.
func (w *walk) files(commit string) (map[string]bool, error) {
	if err := w.checkout("fresh", commit); err != nil {
		return nil, err
	}
	dir := filepath.Join(w.dir, "fresh")
	args := []string{"list", "-deps"}
	pkg := w.main
	if w.mode != "serve" {
		args, pkg = append(args, "-test"), w.mode
	}
	args = append(args, "-f", `{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}
{{end}}{{range .CgoFiles}}{{$d}}/{{.}}
{{end}}{{range .CFiles}}{{$d}}/{{.}}
{{end}}{{range .HFiles}}{{$d}}/{{.}}
{{end}}{{range .SFiles}}{{$d}}/{{.}}
{{end}}{{range .EmbedFiles}}{{$d}}/{{.}}
{{end}}{{range .TestEmbedFiles}}{{$d}}/{{.}}
{{end}}`, pkg)
	out, err := command(filepath.Join(dir, w.module), "go", args...)
	if err != nil {
		return nil, err
	}
	files := map[string]bool{}
	for l := range strings.Lines(out) {
		if f, ok := strings.CutPrefix(strings.TrimSpace(l), dir+"/"); ok {
			files[f] = true
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("%s has no files", pkg)
	}
	return files, nil
}
