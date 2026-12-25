package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// signalGroup also ends what the process started, as go test does with a test
// binary.
func TestSignalGroup(t *testing.T) {
	dir := t.TempDir()
	alive := filepath.Join(dir, "alive")
	if err := os.WriteFile(filepath.Join(dir, "hold"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := exec.Command(os.Args[0])
	c.Dir, c.Env = dir, append(os.Environ(), "HGO_TEST_HOOK="+dir, "HGO_TEST_PARENT=1")
	shield(c)
	if err := c.Start(); err != nil {
		t.Fatal(err)
	}
	if err := bindToHgo(c.Process); err != nil {
		t.Error(err)
	}
	waitUntil(t, "running", func() bool { return exists(alive) })
	signalGroup(c.Process, os.Kill)
	if err := c.Wait(); err == nil {
		t.Error("the process ended by itself")
	}
	size := func() int64 {
		fi, err := os.Stat(alive)
		if err != nil {
			t.Fatal(err)
		}
		return fi.Size()
	}
	last := int64(-1)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(200 * time.Millisecond) {
		now := size()
		if now == last {
			break
		}
		if last = now; time.Now().After(end) {
			_ = os.Remove(filepath.Join(dir, "hold"))
			t.Fatal("what it started still runs")
		}
	}
}
