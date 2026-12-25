//go:build e2e

package e2e

import (
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

var buildingLine = regexp.MustCompile(`^hgo › building`)

// shaped returns a program whose page has the value, the process id and what
// lib.Name says. Other fields need a restart. When it is asked to end, it tells
// whether the file it runs from is still there as it was.
func shaped(fields, value string) string {
	return serve("\t\"os/signal\"\n\t\"syscall\"\n\n\t\"example.com/app/lib\"", value+", os.Getpid(), lib.Name(), fmt.Sprintf(\"%T\", state)[5:]", `
var state struct{ `+fields+` }

func missing() int // only the linker notices, since there is an assembly file

func init() {
	exe, _ := os.Executable()
	before, _ := os.Stat(exe)
	end := make(chan os.Signal, 1)
	signal.Notify(end, syscall.SIGTERM)
	go func() {
		<-end
		now, _ := os.Stat(exe)
		fmt.Println("own file:", now != nil && os.SameFile(now, before) && now.ModTime().Equal(before.ModTime()))
		os.Exit(0)
	}()
	http.HandleFunc("/exe", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, exe) })
	http.HandleFunc("/exit", func(w http.ResponseWriter, r *http.Request) { os.Exit(7) })
}
`)
}

func shapedLib(name string) string {
	return "package lib\n\nimport _ \"embed\"\n\n//go:embed note.txt\nvar note string\n\nfunc Name() string { return \"" + name + "\" + note }\n"
}

// TestRestartBuild: a restart builds the new program before it stops the old
// one, which goes on if the build fails.
func TestRestartBuild(t *testing.T) {
	for _, o := range []string{"", filepath.Join(t.TempDir(), "prog"+exe)} {
		name, flags := "in hgo's folder", []string(nil)
		if o != "" {
			name, flags = "with -o", []string{"-o", o}
		}
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "main.go": shaped("A int", `"v1"`), "lib/lib.go": shapedLib("one"), "lib/note.txt": "", "empty.s": ""})
			addr := freeAddr(t)
			s := StartFlags(t, dir, ".", addr, flags, addr)
			page := func(what, want string) (pid string) {
				t.Helper()
				f := strings.Fields(s.Body("/"))
				if len(f) < 3 || f[0]+" "+f[2]+" "+strings.Join(f[3:], " ") != want {
					t.Fatalf("%s: the page is %q, want %q and a process id\n%s", what, f, want, s.Log())
				}
				return f[1]
			}
			wait := func(re *regexp.Regexp) {
				t.Helper()
				if _, ok := s.Wait(re, 2*time.Minute); !ok {
					t.Fatalf("no line %s:\n%s", re, s.Log())
				}
			}
			goesOn := regexp.MustCompile(`^hgo · the old program goes on, waiting for the next save$`)
			const a, b = "one t { A int }", "one t { B int }"

			first := page("before", "v1 "+a)
			file := s.Body("/exe")
			save(t, s, map[string]string{"main.go": shaped("B int", `"v2"`)})
			wait(buildingLine)
			if page("during the build", "v1 "+a) != first {
				t.Error("during the build: another program")
			}
			save(t, s, map[string]string{"main.go": shaped("B int", `"v3"`)})
			wait(watchingLine)
			s.waitServing()
			second := page("saved again during the build", "v3 "+b)
			if n := strings.Count(s.Log(), "hgo ● watching"); n != 2 {
				t.Errorf("started %d programs, want 2:\n%s", n, s.Log())
			}
			if now := s.Body("/exe"); now != file || o != "" && now != o {
				t.Errorf("the new program runs from %s, the old one from %s", now, file)
			}
			if log := s.Log(); strings.Contains(log, "own file: false") || runtime.GOOS != "windows" && !strings.Contains(log, "own file: true") {
				t.Errorf("the old program's file did not stay until it ended:\n%s", log)
			}

			// The new code compiles, and can't be linked.
			save(t, s, map[string]string{"main.go": shaped("C int", `"v4", missing()`)})
			wait(goesOn)
			if page("after a build that failed", "v3 "+b) != second {
				t.Error("after a build that failed: another program")
			}
			save(t, s, map[string]string{"lib/lib.go": shapedLib("two")})
			wait(goesOn)
			if page("after another", "v3 "+b) != second {
				t.Error("after another build that failed: another program")
			}
			step := func(what string, files map[string]string, want Verdict, wantPage string) string {
				t.Helper()
				save(t, s, files)
				if v, detail := s.Verdict(); v != want {
					t.Fatalf("%s: %s %s, want %s", what, v, detail, want)
				}
				return page(what, wantPage)
			}
			third := step("fixed", map[string]string{"main.go": shaped("C int", `"v5"`)}, Restart, "v5 two t { C int }")
			if step("a patch after it", map[string]string{"lib/lib.go": shapedLib("three")}, Patched, "v5 three t { C int }") != third {
				t.Error("a patch: another program")
			}

			// What is fixed after a build that failed could be patched, but the
			// restart is still due for the embedded file of the other package.
			save(t, s, map[string]string{"lib/note.txt": "+note"})
			wait(buildingLine)
			save(t, s, map[string]string{"main.go": shaped("C int", `"v6"+undefined`)})
			wait(goesOn)
			if page("after a build that a save broke", "v5 three t { C int }") != third {
				t.Error("after a build that a save broke: another program")
			}
			step("fixed again", map[string]string{"main.go": shaped("C int", `"v7"`)}, Restart, "v7 three+note t { C int }")

			// The program ends by itself, and hgo with it.
			save(t, s, map[string]string{"main.go": shaped("D int", `"v8"`)})
			wait(buildingLine)
			s.Get("/exit")
			for range s.lines {
			}
			s.stop()
			if code := s.cmd.ProcessState.ExitCode(); code != 7 || strings.Contains(s.Log(), "hgo ✗ build failed: signal") {
				t.Errorf("the program exited during the build: exit code %d, want 7", code)
			}
		})
	}
}

// TestRestartSaving: a program that writes to a folder that it embeds must not
// keep hgo building for good.
func TestRestartSaving(t *testing.T) {
	prog := func(field string) map[string]string {
		return map[string]string{"main.go": serve("\t\"embed\"\n\t\"time\"", "fmt.Sprintf(\"%+v\", state)", `
//go:embed data
var data embed.FS

var state struct{ `+field+` int }

func init() {
	http.HandleFunc("/write", func(w http.ResponseWriter, r *http.Request) {
		go func() {
			for i := 0; ; i++ {
				_ = os.WriteFile("data/log.txt", fmt.Append(nil, i), 0o600)
				time.Sleep(20 * time.Millisecond)
			}
		}()
	})
}
`), "data/log.txt": "x"}
	}
	s := startOne(t, prog("A"))
	s.Get("/write")
	if v, detail := s.Verdict(); v != Restart {
		t.Fatalf("%s %s, want a restart", v, detail)
	}
	step(t, s, "after it", prog("B"), Restart, "{B:0}")
}
