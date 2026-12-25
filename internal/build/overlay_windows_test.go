package build

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// What Windows says to someone who opens a.go while a save replaces it.
var errInUse error = &fs.PathError{Op: "open", Path: "a.go", Err: syscall.Errno(32)}

// A file that is in the middle of a save is read a moment later.
func TestReadInUse(t *testing.T) {
	for _, tc := range []struct {
		err   error
		tries int
	}{{errInUse, 3}, {&fs.PathError{Op: "open", Path: "a.go", Err: syscall.Errno(5)}, 3}, {fs.ErrNotExist, 1}} {
		tries := 0
		data, err := whenFree(func(string) (string, error) {
			if tries++; tries < 3 {
				return "", tc.err
			}
			return "package a", nil
		}, "a.go")
		if tries != tc.tries || (err == nil) != (tries == 3) || (data == "package a") != (tries == 3) {
			t.Errorf("%v: %d tries, %q, %v", tc.err, tries, data, err)
		}
	}
}

// This program is the go command of TestRunInUse: it can't read a file the
// first times. With -e it doesn't fail for that.
func init() {
	count, free := os.Getenv("HGO_TEST_COUNT"), os.Getenv("HGO_TEST_FREE")
	if count == "" {
		return
	}
	was, _ := os.ReadFile(count)
	if err := os.WriteFile(count, append(was, '.'), 0o600); err != nil {
		panic(err)
	}
	switch {
	case free != "" && len(was) >= len(free):
		fmt.Println("listed")
	case os.Args[len(os.Args)-1] == "-e":
		fmt.Printf("{\"Error\": {\"Err\": %q}}\n", errInUse)
	default:
		fmt.Fprintln(os.Stderr, errInUse)
		os.Exit(1)
	}
	os.Exit(0)
}

// So is one that the go command reads.
func TestRunInUse(t *testing.T) {
	for _, args := range [][]string{{"list"}, {"list", "-e"}} {
		count := filepath.Join(t.TempDir(), "count")
		out, err := Run(t.TempDir(), []string{"HGO_TEST_COUNT=" + count, "HGO_TEST_FREE=.."}, os.Args[0], args...)
		if tries, _ := os.ReadFile(count); err != nil || out != "listed\n" || len(tries) != 3 {
			t.Errorf("%q: %q, %v after %d tries", args, out, err, len(tries))
		}
	}
	// It is not for ever.
	began, count := time.Now(), filepath.Join(t.TempDir(), "count")
	_, err := Run(t.TempDir(), []string{"HGO_TEST_COUNT=" + count}, os.Args[0], "list")
	if ce := (*CmdError)(nil); !errors.As(err, &ce) || !strings.Contains(ce.Stderr, errInUse.Error()) {
		t.Errorf("a file that stays in use: %v", err)
	}
	if d := time.Since(began); d < 900*time.Millisecond || d > 30*time.Second {
		t.Errorf("gave up after %v", d)
	}
}
