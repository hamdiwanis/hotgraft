package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Someone else has the old program, or the new one, open for a moment.
func TestInstallInUse(t *testing.T) {
	for _, busy := range []string{"old", "new"} {
		dir := t.TempDir()
		for _, f := range []string{"old", "new"} {
			if err := os.WriteFile(filepath.Join(dir, f), []byte(f), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		name, err := syscall.UTF16PtrFromString(filepath.Join(dir, busy))
		if err != nil {
			t.Fatal(err)
		}
		const share = 0 // with nobody
		h, err := syscall.CreateFile(name, syscall.GENERIC_READ, share, nil, syscall.OPEN_EXISTING, 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		time.AfterFunc(200*time.Millisecond, func() { _ = syscall.CloseHandle(h) })
		err = install(filepath.Join(dir, "new"), filepath.Join(dir, "old"))
		if got, _ := os.ReadFile(filepath.Join(dir, "old")); err != nil || string(got) != "new" {
			t.Errorf("%s in use: %v; the program is %q", busy, err, got)
		}
	}
}
