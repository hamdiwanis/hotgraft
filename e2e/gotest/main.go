// Command gotest runs the programs of Go's own test suite, in $GOROOT/test,
// under hgo and checks that a patched program does what a fresh start does:
// the same output and exit code. There are about a thousand of them. Each
// tries one thing of the language, the compiler or the runtime. Run it in a
// checkout of hotgraft:
//
//	go run ./e2e/gotest -run '^chan/'        # some programs
//	go run ./e2e/gotest -shard 1/4           # a quarter of them
//	go run ./e2e/gotest -go go1.26.12 -v     # with another toolchain
//
// Every program is saved in two ways while it runs:
//
//	new: it does nothing yet, and the save brings the whole program. This
//	     tests what a patch loads: functions, types, constants, globals.
//	all: it is the program, and the save changes every function but init.
//	     This tests what a patch finds: globals with their values, types and
//	     method tables, function values that exist already.
//
// What was in main runs after that, with the garbage collector all the time.
//
// A restart is fine if the program is in expected.txt, which has the reasons.
// The exit code is 1 if a program did something else than a fresh start, if one
// that is not in the list restarted, or if hgo failed. If a program in the list
// is patched, or restarts for another reason, there is only a note.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
)

func main() {
	var (
		goBin   = flag.String("go", "go", "go command that builds hgo and the programs")
		hgo     = flag.String("hgo", "", "hgo to test (default: built from this checkout)")
		tests   = flag.String("tests", "", "folder with the programs (default: $GOROOT/test of the go command)")
		run     = flag.String("run", "", "only programs whose name matches this regular expression, such as '^chan/sieve1.go'")
		shard   = flag.String("shard", "1/1", "I/N: only the I-th of N parts of the programs")
		mode    = flag.String("mode", "", "only one way to save, new or all (default: both)")
		jobs    = flag.Int("j", max(1, runtime.NumCPU()/2), "how many programs to test at a time")
		dir     = flag.String("dir", "", "work in this folder and leave everything there (default: a temporary one)")
		verbose = flag.Bool("v", false, "also list the programs that are as they should be")
	)
	flag.Parse()
	if flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	failed, err := suite{*goBin, *hgo, *tests, *run, *shard, *mode, *jobs, *dir, *verbose}.run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "gotest:", err)
		os.Exit(2)
	}
	if failed {
		os.Exit(1)
	}
}

// suite has the values of the flags.
type suite struct {
	goBin, hgo, tests, pattern, shard, mode string
	jobs                                    int
	dir                                     string
	verbose                                 bool
}

func (s suite) run() (failed bool, err error) {
	modes := []string{"new", "all"}
	if s.mode != "" {
		if s.mode != "new" && s.mode != "all" {
			return false, fmt.Errorf("-mode %s: it is new or all", s.mode)
		}
		modes = []string{s.mode}
	}
	pattern, err := regexp.Compile(s.pattern)
	if err != nil {
		return false, err
	}
	want, err := parseExpected(expectedList)
	if err != nil {
		return false, err
	}
	tc, err := newToolchain(s.goBin)
	if err != nil {
		return false, err
	}
	if s.tests == "" {
		s.tests = filepath.Join(tc.goroot, "test")
	}
	programs, err := findPrograms(s.tests, tc.tags)
	if errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("%w\nThe toolchains that the go command downloads by itself come without this folder. "+
			"Use one from https://go.dev/dl, or give the folder with -tests", err)
	}
	if err != nil {
		return false, err
	}
	all := len(programs)
	if programs, err = part(programs, s.shard); err != nil {
		return false, err
	}
	var picked []program
	for _, p := range programs {
		if pattern.MatchString(p.name) {
			picked = append(picked, p)
		}
	}
	if len(picked) == 0 {
		return false, fmt.Errorf("none of the %d programs in %s is picked by -run and -shard", all, s.tests)
	}
	fmt.Printf("%s: %d of %d programs in %s\n", tc.version, len(picked), all, s.tests)

	keep := s.dir != ""
	if !keep {
		if s.dir, err = os.MkdirTemp("", "hotgraft-gotest-"); err != nil {
			return false, err
		}
		defer os.RemoveAll(s.dir)
	} else if s.dir, err = filepath.Abs(s.dir); err != nil {
		return false, err
	}
	if s.hgo == "" {
		s.hgo = filepath.Join(s.dir, "hgo.exe") // Windows wants the ending
		c := exec.Command(s.goBin, "build", "-o", s.hgo, "github.com/hamdiwanis/hotgraft/cmd/hgo")
		c.Env = append(os.Environ(), "GOTOOLCHAIN=local")
		if out, err := c.CombinedOutput(); err != nil {
			return false, fmt.Errorf("building hgo: %w\n%s", err, out)
		}
	} else if s.hgo, err = exec.LookPath(s.hgo); err != nil {
		return false, err
	} else if s.hgo, err = filepath.Abs(s.hgo); err != nil {
		return false, err
	}

	counts := map[string]int{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	next := make(chan program)
	for range s.jobs {
		wg.Go(func() {
			for p := range next {
				t := &trial{program: p, goBin: s.goBin, hgo: s.hgo, language: tc.version,
					dir: filepath.Join(s.dir, strings.NewReplacer("/", "_", ".go", "").Replace(p.name))}
				for _, mode := range modes {
					o := outcome{kind: skipped}
					if !want.skips(p.name, mode) {
						o = t.save(mode)
					}
					bad, text := want.judge(p.name, mode, o)
					mu.Lock()
					counts[o.kind]++
					failed = failed || bad
					switch {
					case bad:
						fmt.Printf("✗ %s (%s): %s\n", p.name, mode, text)
						if o.details != "" {
							fmt.Print(indent(o.details))
						}
						fmt.Printf("      again: %s\n", s.again(p.name, mode))
					case text != "":
						fmt.Printf("· %s (%s): %s\n", p.name, mode, text)
					case s.verbose:
						fmt.Printf("✓ %s (%s): %s\n", p.name, mode, o)
					}
					mu.Unlock()
				}
				if !keep {
					os.RemoveAll(t.dir) // each has two programs of some megabytes
				}
			}
		})
	}
	for _, p := range picked {
		next <- p
	}
	close(next)
	wg.Wait()

	for _, kind := range kinds {
		if counts[kind] > 0 {
			fmt.Printf("%6d %s\n", counts[kind], kind)
		}
	}
	return failed, nil
}

// again is the command that repeats one test and leaves its files.
func (s suite) again(name, mode string) string {
	return fmt.Sprintf("go run ./e2e/gotest -go %s -tests %s -mode %s -run '^%s$' -dir DIR", s.goBin, s.tests, mode, regexp.QuoteMeta(name))
}

// indent puts text under a line of the report.
func indent(text string) string {
	return "      " + strings.ReplaceAll(strings.TrimRight(text, "\n"), "\n", "\n      ") + "\n"
}
