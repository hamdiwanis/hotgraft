package agent

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"syscall"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// TestCrashOutput runs itself as a program of hgo's: the parent has left it the
// file.
func TestCrashOutput(t *testing.T) {
	const how, own = "HOTGRAFT_TEST_CRASH", "HOTGRAFT_TEST_CRASH_OWN"
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{exe, "-test.run=^TestCrashOutput$"}
	switch os.Getenv(how) {
	case "own":
		f, err := os.Create(os.Getenv(own))
		if err != nil || debug.SetCrashOutput(f, debug.CrashOptions{}) != nil {
			t.Fatal("no crash output", err)
		}
		crashOutput() // as if the program had set its own before the agent started
		fallthrough
	case "panic":
		go panic("boom")
		select {}
	case "child":
		c := exec.Command(args[0], args[1:]...)
		c.Env = append(os.Environ(), how+"=panic")
		if err := c.Run(); err == nil {
			t.Fatal("the child did not crash")
		}
		os.Exit(2)
	case "exec":
		t.Setenv(how, "panic")
		t.Fatal(syscall.Exec(exe, args, os.Environ()))
	}

	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if _, err := proto.SocketDir(); err != nil {
		t.Fatal(err)
	}
	file := proto.CrashPath(os.Getpid())
	for _, tc := range []struct {
		how             string
		left, want, own bool // the file is there, and has the crash; the program's own does
	}{
		{"panic", true, true, false},
		{"panic", false, false, false},
		{"own", true, false, true},
		{"child", true, false, false},
		{"exec", true, true, false},
	} {
		if tc.how == "exec" && runtime.GOOS == "windows" {
			continue
		}
		_ = os.Remove(file)
		if tc.left {
			if err := os.WriteFile(file, nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		mine := filepath.Join(t.TempDir(), "own")
		c := exec.Command(args[0], args[1:]...)
		c.Env = append(os.Environ(), how+"="+tc.how, own+"="+mine)
		out, err := c.CombinedOutput()
		if c.ProcessState.ExitCode() != 2 {
			t.Fatalf("%s: %v, want exit status 2\n%s", tc.how, err, out)
		}
		has := func(file string) bool {
			text, _ := os.ReadFile(file)
			return strings.HasPrefix(string(text), "panic: boom\n\ngoroutine ")
		}
		_, err = os.Stat(file)
		if left := err == nil; left != tc.left || has(file) != tc.want || has(mine) != tc.own {
			t.Errorf("%s: hgo's file is there: %v (want %v), and has the crash: %v (want %v); the program's own: %v (want %v)",
				tc.how, left, tc.left, has(file), tc.want, has(mine), tc.own)
		}
	}
}
