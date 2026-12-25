// Command release builds the files of a release: hgo for every platform in an
// archive with the licences, a list of what is in it (an SBOM) and the
// checksums. Run it in the root of a checkout:
//
//	go run ./internal/release                     # a trial, into dist
//	go run ./internal/release -version v0.6.0     # HEAD must have that tag
//
// It only builds. .github/workflows/release.yml runs it for a pushed tag and
// makes a draft release of the files. The same commit and version of Go give
// the same files, bit for bit, on any machine.
package main

import (
	"debug/buildinfo"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"time"
)

const modulePath = "github.com/hamdiwanis/hotgraft"

// targets are the platforms of docs/internals/platforms.md.
var targets = []target{
	{"darwin", "amd64"}, {"darwin", "arm64"},
	{"linux", "amd64"}, {"linux", "arm64"},
	{"windows", "amd64"}, {"windows", "arm64"},
}

type target struct{ goos, goarch string }

// name has no version in it, so that releases/latest/download/NAME keeps
// leading to the newest release.
func (t target) name() string { return "hgo_" + t.goos + "_" + t.goarch }

func (t target) exe() string {
	if t.goos == "windows" {
		return "hgo.exe"
	}
	return "hgo"
}

func (t target) archive() string {
	if t.goos == "windows" {
		return t.name() + ".zip"
	}
	return t.name() + ".tar.gz"
}

// licences go into every archive, under the paths NOTICE refers to.
var licences = []string{
	"LICENSE",
	"NOTICE",
	"internal/goloader/LICENSE",
	"internal/goloader/toolchain/LICENSE",
	"internal/goloader/x86asm/LICENSE",
}

func main() {
	version := flag.String("version", "", "version to release: the tag of the commit that is checked out (default: whatever the commit's version is)")
	out := flag.String("o", "dist", "folder for the files; it must be empty or not exist")
	notes := flag.String("notes", "", "file for the release notes, the version's section of CHANGELOG.md (without -version, the first one)")
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := release(*version, *out, *notes); err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func release(version, out, notes string) error {
	// First what can be wrong without building anything.
	changelog, err := os.ReadFile("CHANGELOG.md")
	if err != nil {
		return err
	}
	text, err := section(string(changelog), version)
	if err != nil {
		return err
	}
	if old, err := os.ReadDir(out); err == nil && len(old) > 0 {
		return fmt.Errorf("%s has files already (%s, ...); remove it or name another folder with -o", out, old[0].Name())
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	bin, err := os.MkdirTemp("", "hotgraft-release-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(bin)

	var texts []file
	for _, l := range licences {
		data, err := os.ReadFile(filepath.FromSlash(l))
		if err != nil {
			return err
		}
		texts = append(texts, file{name: l, mode: 0o644, data: data})
	}

	var first *debug.BuildInfo
	for _, t := range targets {
		exe := filepath.Join(bin, t.name(), t.exe())
		info, err := build(t, exe)
		if err != nil {
			return err
		}
		if err := checkVersion(info, version); err != nil {
			return err
		}
		if first == nil {
			first = info
		} else if a, b := contents(first), contents(info); a != b {
			// The SBOM describes all of them at once.
			return fmt.Errorf("%s is built from other modules than %s:\n%s\nand\n%s", t.name(), targets[0].name(), b, a)
		}
		if t.goos == runtime.GOOS && t.goarch == runtime.GOARCH {
			got, err := exec.Command(exe, "version").CombinedOutput()
			if want := "hgo " + info.Main.Version + "\n"; err != nil || string(got) != want {
				return fmt.Errorf("hgo version: %v, printed %q, want %q", err, got, want)
			}
		}
		data, err := os.ReadFile(exe)
		if err != nil {
			return err
		}
		files := append([]file{{name: t.exe(), mode: 0o755, data: data}}, texts...)
		if err := writeArchive(filepath.Join(out, t.archive()), t.name(), files, commitTime(info)); err != nil {
			return err
		}
		fmt.Println(filepath.Join(out, t.archive()))
	}

	sbom, err := makeSBOM(first)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(out, "hgo.spdx.json"), sbom, 0o644); err != nil {
		return err
	}
	if err := writeChecksums(out); err != nil {
		return err
	}
	if notes != "" {
		// Not earlier: a new file in the checkout is an uncommitted change,
		// and would be in the version.
		if err := os.WriteFile(notes, []byte(text), 0o644); err != nil {
			return err
		}
	}
	fmt.Printf("hgo %s, built with %s\n", first.Main.Version, first.GoVersion)
	return nil
}

// build compiles hgo for t and returns what the go command recorded in it.
func build(t target, exe string) (*debug.BuildInfo, error) {
	c := exec.Command("go", "build", "-trimpath", "-buildvcs=true", "-o", exe, "./cmd/hgo")
	// Everything that changes the output is set here, so that settings of
	// the machine it runs on don't.
	c.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+t.goos, "GOARCH="+t.goarch,
		"GOAMD64=v1", "GOARM64=v8.0", "GOENV=off", "GOFLAGS=", "GOEXPERIMENT=", "GOFIPS140=off", "GOWORK=off")
	if out, err := c.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build for %s/%s: %v\n%s", t.goos, t.goarch, err, out)
	}
	return buildinfo.ReadFile(exe)
}

// checkVersion makes sure that the binary says it is the version to release.
// The go command takes its version from git: the tag, if the commit has one
// and nothing is changed.
func checkVersion(info *debug.BuildInfo, want string) error {
	switch got := info.Main.Version; {
	case info.Main.Path != modulePath || got == "" || got == "(devel)":
		return fmt.Errorf("the go command found no version for %s %s; is this a git checkout?", info.Main.Path, got)
	case want != "" && got != want:
		return fmt.Errorf("the version of this checkout is %s, not %s: is the commit tagged, without uncommitted changes?", got, want)
	}
	return nil
}

// contents lists the modules in a binary.
func contents(info *debug.BuildInfo) string {
	s := info.GoVersion + " " + info.Main.Version
	for _, m := range info.Deps {
		for m.Replace != nil {
			m = m.Replace
		}
		s += "\n" + m.Path + " " + m.Version
	}
	return s
}

func setting(info *debug.BuildInfo, key string) string {
	for _, s := range info.Settings {
		if s.Key == key {
			return s.Value
		}
	}
	return ""
}

// commitTime is the time of everything in a release.
func commitTime(info *debug.BuildInfo) time.Time {
	t, err := time.Parse(time.RFC3339, setting(info, "vcs.time"))
	if err != nil {
		return time.Unix(0, 0).UTC()
	}
	return t.UTC()
}

// section returns the text under the changelog's heading for a version: a
// line "## v0.6.0" or "## v0.6.0 — date". Without a version it is the first
// section, whatever it says.
func section(changelog, version string) (string, error) {
	var text []string
	found := false
	for l := range strings.Lines(strings.ReplaceAll(changelog, "\r\n", "\n")) {
		if h, ok := strings.CutPrefix(l, "## "); ok {
			if found {
				break
			}
			f := strings.Fields(h)
			found = version == "" || len(f) > 0 && f[0] == version
			continue
		}
		if found {
			text = append(text, l)
		}
	}
	s := strings.TrimSpace(strings.Join(text, "")) + "\n"
	switch {
	case !found:
		return "", errors.New("CHANGELOG.md has no section for " + version)
	case s == "\n" && version != "":
		return "", errors.New("CHANGELOG.md says nothing about " + version)
	}
	return s, nil
}
