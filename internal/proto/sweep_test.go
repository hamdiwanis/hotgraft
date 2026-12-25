package proto

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestSweep(t *testing.T) {
	short := "/tmp" // socket paths have to be shorter than t.TempDir's on macOS
	if runtime.GOOS == "windows" {
		short = ""
	}
	base, err := os.MkdirTemp(short, "hg-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) }) // after the listeners are closed
	t.Setenv("XDG_RUNTIME_DIR", base)
	dir, err := SocketDir()
	if err != nil {
		t.Fatal(err)
	}
	socket := func(name string, listens bool) {
		t.Helper()
		ln, err := net.Listen("unix", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if listens {
			t.Cleanup(func() { ln.Close() })
		} else {
			ln.(*net.UnixListener).SetUnlinkOnClose(false)
			ln.Close()
		}
	}
	file := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	socket("1.sock", false) // left by a killed program
	socket("3.sock", true)  // in use
	socket("6.run", false)
	socket("7.run", true)
	file("4.failed")
	mine := filepath.Base(CrashPath(os.Getpid())) // of an hgo that runs for long
	file(mine)
	file("99999999.crash") // of one that was killed
	file("notes.txt")      // not ours
	socket("x.sock", false)
	time.Sleep(50 * time.Millisecond) // file times can be a little behind
	old := time.Now()
	time.Sleep(50 * time.Millisecond)
	socket("2.sock", false) // may be about to listen
	file("5.failed")
	file("99999998.crash")

	// Windows can't change the time of a socket, so the clock goes on instead.
	now = func() time.Time { return old.Add(time.Minute) }
	defer func() { now = time.Now }()
	Sweep()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var left []string
	for _, e := range ents {
		left = append(left, e.Name())
	}
	want := []string{"2.sock", "3.sock", "5.failed", "7.run", "99999998.crash", mine, "notes.txt", "x.sock"}
	slices.Sort(want)
	if !slices.Equal(left, want) {
		t.Errorf("left %v, want %v", left, want)
	}
}
