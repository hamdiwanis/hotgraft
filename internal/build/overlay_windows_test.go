package build

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A file that someone else has open for himself, as in the middle of a save,
// is read a moment later.
func TestReadInUse(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.go")
	if err := os.WriteFile(file, []byte("package a\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inUse(t, file, 100*time.Millisecond)
	if data, err := FS.ReadFile(file); err != nil || string(data) != "package a\n" {
		t.Errorf("%q, %v", data, err)
	}
	if _, err := FS.ReadFile(file + "x"); err == nil {
		t.Error("read a file that is not there")
	}
}

// inUse has file open for this test alone, for a time.
func inUse(t *testing.T, file string, d time.Duration) {
	t.Helper()
	name, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	const nobody = 0 // else may open it
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, nobody, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(d, func() { _ = syscall.CloseHandle(h) })
}

// So is one that the go command reads, also with -e, where it does not fail.
func TestRunInUse(t *testing.T) {
	dir := t.TempDir()
	for name, data := range map[string]string{"go.mod": "module example.com/a\n\ngo 1.25\n", "a.go": "package a\n\nimport _ \"errors\"\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"list", "-json=Imports,Error"}
	if _, err := Run(dir, nil, "go", args...); err != nil { // the first can take seconds
		t.Fatal(err)
	}
	for _, args := range [][]string{args, append(args, "-e")} {
		inUse(t, filepath.Join(dir, "a.go"), 500*time.Millisecond)
		out, err := Run(dir, nil, "go", args...)
		if err != nil || !strings.Contains(out, `"errors"`) || strings.Contains(out, "Error") {
			t.Errorf("%q: %s, %v", args, out, err)
		}
	}
}
