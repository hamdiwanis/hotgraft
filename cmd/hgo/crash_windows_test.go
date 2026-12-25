package main

import (
	"os"
	"strconv"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// An exception that nobody handles ends a program with the exception's code.
// The programs here are this test, which exits with that code.
func TestReadCrashException(t *testing.T) {
	const how = "HGO_TEST_EXIT"
	if code, err := strconv.ParseInt(os.Getenv(how), 0, 64); err == nil {
		os.Exit(int(code))
	}
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if _, err := proto.SocketDir(); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, code, want string }{
		{"access violation", "0xc0000005", "exit status 0xc0000005"},
		{"exception of a library", "0xe06d7363", "exit status 0xe06d7363"},
		{"Ctrl-C", "0xc000013a", ""},
		{"os.Exit(-1)", "-1", ""},
		{"os.Exit(2)", "2", ""},
	} {
		t.Setenv(how, tc.code)
		p, err := startProcess(exe, []string{"-test.run=^TestReadCrashException$"}, true)
		if err != nil {
			t.Fatal(err)
		}
		<-p.done
		got := ""
		if p.crash != nil {
			got = p.crash.message
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q (%v)", tc.name, got, tc.want, p.err)
		}
		p.cleanup()
		if _, err := os.Stat(p.crashFile); err == nil {
			t.Errorf("%s: the file is left", tc.name)
		}
	}
}
