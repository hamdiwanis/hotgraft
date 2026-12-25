package build

import (
	"os"
	"path/filepath"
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
	name, err := syscall.UTF16PtrFromString(file)
	if err != nil {
		t.Fatal(err)
	}
	const nobody = 0 // else may open it
	h, err := syscall.CreateFile(name, syscall.GENERIC_READ, nobody, nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(100*time.Millisecond, func() { _ = syscall.CloseHandle(h) })
	if data, err := FS.ReadFile(file); err != nil || string(data) != "package a\n" {
		t.Errorf("%q, %v", data, err)
	}
	if _, err := FS.ReadFile(file + "x"); err == nil {
		t.Error("read a file that is not there")
	}
}
