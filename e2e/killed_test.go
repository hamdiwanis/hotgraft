//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

// beatGo is a function that lets the file name in dir grow, for as long as the
// process lives.
func beatGo(dir string) string {
	return `
func beat(name string) {
	for {
		f, err := os.OpenFile(` + "`" + dir + string(filepath.Separator) + "`" + `+name, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			panic(err)
		}
		f.WriteString(".")
		f.Close()
		time.Sleep(5 * time.Millisecond)
	}
}
`
}

// killHgo waits until all of the files grow, kills hgo, and checks that they
// stop growing.
func killHgo(t *testing.T, hgo *os.Process, dir string, files ...string) {
	t.Helper()
	size := func(name string) int64 {
		fi, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			return 0
		}
		return fi.Size()
	}
	for _, name := range files {
		before := size(name)
		waitFor(t, name+" runs", func() bool { return size(name) > before })
	}
	if err := hgo.Kill(); err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		waitFor(t, name+" ended", func() bool {
			before := size(name)
			time.Sleep(200 * time.Millisecond)
			return size(name) == before
		})
	}
}

// TestKilled kills hgo, which can do nothing about it: what it started ends all
// the same.
func TestKilled(t *testing.T) {
	t.Run("run", func(t *testing.T) {
		beats := t.TempDir()
		hook := t.TempDir()
		writeFiles(t, hook, map[string]string{"go.mod": "module example.com/hook\n\ngo 1.25\n",
			"main.go": "package main\n\nimport (\n\t\"os\"\n\t\"time\"\n)\n\nfunc main() { beat(\"command\") }\n" + beatGo(beats)})
		if err := run(hook, goBin(), "build", "-o", "hook"+exe, "."); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		prog := func(value string) string {
			return serve("\t\"os/signal\"\n\t\"syscall\"\n\t\"time\"", value, beatGo(beats)+`
func init() {
	go beat("program")
	asked := make(chan os.Signal, 1)
	signal.Notify(asked, syscall.SIGTERM)
	go func() {
		<-asked
		go beat("asked")
		time.Sleep(100 * time.Millisecond)
		os.Exit(0)
	}()
}
`)
		}
		writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "main.go": prog(`"a1"`)})
		addr := freeAddr(t)
		// The echo keeps the shell in between.
		s := StartFlags(t, dir, ".", addr, []string{"-on-patch", `"` + filepath.Join(hook, "hook"+exe) + `" && echo hook done`}, addr)
		mustPatch(t, s, map[string]string{"main.go": prog(`"a2"`)})
		killHgo(t, s.cmd.Process, beats, "program", "command")
		if _, err := os.Stat(filepath.Join(beats, "asked")); err != nil && runtime.GOOS != "windows" {
			t.Error("the program was not asked to exit")
		}
		// Its port is free for the next one.
		s = Start(t, dir, ".", addr, addr)
		if got := s.Body("/"); got != "a2\n" {
			t.Errorf("the next hgo run: %q", got)
		}
	})

	// TestMain starts what runs all the time, or the test itself does.
	tests := func(t *testing.T, main, test string, flags ...string) (*testSession, string) {
		beats := t.TempDir()
		return startTests(t, map[string]string{
			"a_test.go": "package app\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nfunc TestMain(m *testing.M) {\n\t" + main +
				"\n\tos.Exit(m.Run())\n}\n\nfunc TestA(t *testing.T) { " + test + " }\n" + beatGo(beats),
		}, flags...), beats
	}
	t.Run("test", func(t *testing.T) {
		s, beats := tests(t, `go beat("tests")`, "")
		s.until(resultLine)
		killHgo(t, s.cmd.Process, beats, "tests")
	})
	t.Run("test during a run", func(t *testing.T) {
		s, beats := tests(t, "", `beat("tests")`)
		killHgo(t, s.cmd.Process, beats, "tests")
	})
	t.Run("test -fresh", func(t *testing.T) {
		s, beats := tests(t, "", `beat("tests")`, "-fresh")
		killHgo(t, s.cmd.Process, beats, "tests")
	})
}
