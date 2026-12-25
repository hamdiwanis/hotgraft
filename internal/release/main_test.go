package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSection(t *testing.T) {
	const changelog = "# Changelog\n\n## Unreleased\n\n## v0.6.0 — 2027-01-02\n\n### Added\n- A thing.\n\n## v0.5.0 — 2026-12-23\n\n### Fixed\n- Another.\n"
	for _, tc := range []struct{ version, want string }{
		{"v0.6.0", "### Added\n- A thing.\n"},
		{"v0.5.0", "### Fixed\n- Another.\n"},
		{"Unreleased", ""}, // nothing in it
		{"v0.6", ""},
		{"v0.6.1", ""},
	} {
		for _, text := range []string{changelog, strings.ReplaceAll(changelog, "\n", "\r\n")} {
			got, err := section(text, tc.version)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Errorf("section(%q) = %q, %v; want %q", tc.version, got, err, tc.want)
			}
		}
	}
	if got, err := section(changelog, ""); got != "\n" || err != nil {
		t.Errorf("the first section, which is empty: %q, %v", got, err)
	}
	_, released, _ := strings.Cut(changelog, "## Unreleased\n")
	if got, err := section(released, ""); got != "### Added\n- A thing.\n" || err != nil {
		t.Errorf("the first section: %q, %v", got, err)
	}
}

// TestChangelog reads the real one, as a release would.
func TestChangelog(t *testing.T) {
	data, err := os.ReadFile("../../CHANGELOG.md")
	if err != nil {
		t.Fatal(err)
	}
	got, err := section(string(data), "v0.3.1")
	if err != nil || !strings.HasPrefix(got, "### Fixed\n- `hgo help` lists `-poll`") || strings.Contains(got, "v0.3.0") {
		t.Errorf("notes for v0.3.1: %v\n%s", err, got)
	}
}

func TestCheckVersion(t *testing.T) {
	info := func(version string) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Path: modulePath, Version: version}}
	}
	for _, tc := range []struct {
		got, want string
		ok        bool
	}{
		{"v0.6.0", "v0.6.0", true},
		{"v0.6.0", "", true},
		{"v0.5.1-0.20261225043013-d0b371b7a9a0", "", true}, // a trial
		{"v0.5.1-0.20261225043013-d0b371b7a9a0", "v0.6.0", false},
		{"v0.6.0+dirty", "v0.6.0", false},
		{"(devel)", "", false},
		{"", "", false},
	} {
		if err := checkVersion(info(tc.got), tc.want); (err == nil) != tc.ok {
			t.Errorf("checkVersion(%q, %q) = %v", tc.got, tc.want, err)
		}
	}
}

func TestArchives(t *testing.T) {
	mod := time.Date(2026, 12, 25, 4, 30, 12, 0, time.UTC)
	files := []file{{"hgo", 0o755, []byte("program")}, {"internal/x/LICENSE", 0o644, []byte("text")}}
	want := []string{"dir/hgo -rwxr-xr-x program", "dir/internal/x/LICENSE -rw-r--r-- text"}
	entry := func(name string, mode fs.FileMode, at time.Time, r io.Reader) string {
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatal(err)
		}
		if !at.Equal(mod) {
			t.Errorf("%s has the time %v", name, at)
		}
		return fmt.Sprintf("%s %v %s", name, mode, data)
	}

	dir := t.TempDir()
	for _, name := range []string{"a.tar.gz", "a.zip"} {
		path := filepath.Join(dir, name)
		if err := writeArchive(path, "dir", files, mod); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		if name == "a.zip" {
			z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range z.File {
				r, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, entry(f.Name, f.Mode(), f.Modified, r))
			}
		} else {
			g, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				t.Fatal(err)
			}
			for r := tar.NewReader(g); ; {
				h, err := r.Next()
				if err == io.EOF {
					break
				} else if err != nil {
					t.Fatal(err)
				}
				got = append(got, entry(h.Name, h.FileInfo().Mode(), h.ModTime, r))
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s has %q, want %q", name, got, want)
		}
	}

	if err := writeChecksums(dir); err != nil {
		t.Fatal(err)
	}
	var sums string
	for _, name := range []string{"a.tar.gz", "a.zip"} {
		data, _ := os.ReadFile(filepath.Join(dir, name))
		sums += fmt.Sprintf("%x  %s\n", sha256.Sum256(data), name)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, checksums)); string(got) != sums {
		t.Errorf("checksums:\n%swant:\n%s", got, sums)
	}
}

func TestSBOM(t *testing.T) {
	info := &debug.BuildInfo{
		GoVersion: "go1.27.5",
		Main:      debug.Module{Path: modulePath, Version: "v0.6.0"},
		Deps:      []*debug.Module{{Path: "example.com/old", Version: "v1.0.0", Replace: &debug.Module{Path: "example.com/a_dep", Version: "v1.2.3"}}},
		Settings:  []debug.BuildSetting{{Key: "vcs.revision", Value: "d0b371b"}, {Key: "vcs.time", Value: "2026-12-25T04:30:13Z"}},
	}
	data, err := makeSBOM(info)
	if err != nil {
		t.Fatal(err)
	}
	var doc spdxDocument
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if doc.CreationInfo.Created != "2026-12-25T04:30:13Z" {
		t.Errorf("created %s", doc.CreationInfo.Created)
	}
	ids := map[string]bool{doc.SPDXID: true}
	var purls []string
	for _, p := range doc.Packages {
		if ids[p.SPDXID] {
			t.Errorf("%s is there twice", p.SPDXID)
		}
		ids[p.SPDXID] = true
		purls = append(purls, p.Refs[0].Locator)
	}
	for _, p := range []string{"pkg:golang/" + modulePath + "@v0.6.0#cmd/hgo", "pkg:golang/std@1.27.5", "pkg:golang/example.com/a_dep@v1.2.3", copied[0].purl} {
		if !slices.Contains(purls, p) {
			t.Errorf("%s is missing in %q", p, purls)
		}
	}
	if len(doc.Relationships) != len(doc.Packages) {
		t.Errorf("%d relationships for %d packages", len(doc.Relationships), len(doc.Packages))
	}
	for _, r := range doc.Relationships {
		if !ids[r.Element] || !ids[r.Related] {
			t.Errorf("%s %s %s: no such package", r.Element, r.Type, r.Related)
		}
	}
}

// TestCopied: code copied from elsewhere brings its licence. Each has to be in
// the archives, in NOTICE and in the SBOM.
func TestCopied(t *testing.T) {
	root := filepath.Join("..", "..")
	notice, err := os.ReadFile(filepath.Join(root, "NOTICE"))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	err = filepath.WalkDir(filepath.Join(root, "internal"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasPrefix(d.Name(), "LICENSE") {
			rel, err := filepath.Rel(root, p)
			if err != nil {
				return err
			}
			found = append(found, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != len(copied) {
		t.Errorf("licences in %q, but the SBOM has %d copies", found, len(copied))
	}
	for _, l := range found {
		if !slices.Contains(licences, l) {
			t.Errorf("%s is not in the archives", l)
		}
		if !strings.Contains(string(notice), "("+l+")") {
			t.Errorf("NOTICE doesn't name %s", l)
		}
		if !slices.ContainsFunc(copied, func(c component) bool { return c.folder+"/LICENSE" == l }) {
			t.Errorf("the SBOM lacks %s", strings.TrimSuffix(l, "/LICENSE"))
		}
	}
}
