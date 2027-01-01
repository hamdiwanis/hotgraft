//go:build unix

// Command replay measures what hgo does with the history of real programs. It
// starts a program as it was some time ago, under hgo, and then saves one
// commit after the other, as if someone typed them. For each it notes whether
// hgo patched the program or restarted it, and why. Run it in a checkout of
// hotgraft:
//
//	go run ./e2e/replay -run '^gatus$' -n 40     # the last 40 commits that change the program
//	go run ./e2e/replay -report out/*.jsonl      # the numbers
//
// Every project runs twice at the same time, without and with -live-embeds.
// A patched program has to do what a new start of the same commit does:
//
//	serve: it gets the same requests as a program that go build made.
//	tests: hgo test runs the project's own tests, and go test does too.
//
// The commits of a project end at the one that projects.go names, so that
// numbers can be compared. Programs start on ports of 127.0.0.1 and keep their
// files in the work folder. They run with your rights: only add what you trust.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

// record is what came out of one commit.
type record struct {
	Project string
	Mode    string // serve, or the package whose tests ran
	Commit  string
	Subject string
	Kind    string // what changed: code, embed, both, modules
	Lines   int    // added and removed, in the files of the program
	Default outcome
	Embeds  outcome // with -live-embeds
}

// What hgo did with a commit.
const (
	patched   = "patched"
	unchanged = "unchanged" // comments, or code that compiles to the same
	restarted = "restarted"
	failed    = "failed"  // the commit doesn't compile, or the program doesn't start
	problem   = "problem" // hgo had an error, or said nothing
)

type outcome struct {
	What    string
	Reasons []string `json:",omitempty"`
	Ms      float64  `json:",omitempty"` // patched: as hgo says; restarted: until the new program runs
	Visible bool     `json:",omitempty"` // the program answers differently than before
	Ran     int      `json:",omitempty"` // tests, or requests
	Wrong   []string `json:",omitempty"` // not what a new start does
	Startup []string `json:",omitempty"` // functions of which hgo says that only a new start runs them
	Excused []string `json:",omitempty"` // tests that differ, and do without hgo too if they run twice
}

func main() {
	var (
		n      = flag.Int("n", 40, "how many commits that change the program")
		run    = flag.String("run", "", "only projects whose name matches this regular expression")
		mode   = flag.String("mode", "", "serve or tests (default: both)")
		hgo    = flag.String("hgo", "", "hgo to measure (default: built from this checkout)")
		dir    = flag.String("dir", "", "work in this folder and leave everything there (default: a temporary one)")
		port   = flag.Int("port", 18100, "the first of four ports for the programs")
		report = flag.Bool("report", false, "only print the numbers of the files that earlier runs wrote")
	)
	flag.Parse()
	if *report {
		if err := summarize(flag.Args()); err != nil {
			fmt.Fprintln(os.Stderr, "replay:", err)
			os.Exit(1)
		}
		return
	}
	if flag.NArg() > 0 || (*mode != "" && *mode != "serve" && *mode != "tests") {
		flag.Usage()
		os.Exit(2)
	}
	if err := replay(*n, *run, *mode, *hgo, *dir, *port); err != nil {
		fmt.Fprintln(os.Stderr, "replay:", err)
		os.Exit(1)
	}
}

func replay(n int, run, mode, hgo, dir string, port int) error {
	match, err := regexp.Compile(run)
	if err != nil {
		return err
	}
	if dir == "" {
		if dir, err = os.MkdirTemp("", "hgo-replay-"); err != nil {
			return err
		}
		defer os.RemoveAll(dir)
	}
	if dir, err = filepath.Abs(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "out"), 0o755); err != nil {
		return err
	}
	if hgo == "" {
		hgo = filepath.Join(dir, "hgo")
		if out, err := exec.Command("go", "build", "-o", hgo, "./cmd/hgo").CombinedOutput(); err != nil {
			return fmt.Errorf("building hgo: %w\n%s", err, out)
		}
	}
	goflags := os.Getenv("GOFLAGS")
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-stop
		killAll()
		os.Exit(1)
	}()
	defer killAll()

	var files []string
	for _, p := range projects {
		if !match.MatchString(p.name) {
			continue
		}
		// A patch does not change the commit that Go notes in a program.
		if err := os.Setenv("GOFLAGS", strings.TrimSpace(goflags+" -buildvcs=false "+p.flags)); err != nil {
			return err
		}
		var modes []string
		if p.args != nil && mode != "tests" {
			modes = append(modes, "serve")
		}
		if mode != "serve" {
			modes = append(modes, p.tests...)
		}
		for _, m := range modes {
			w := &walk{project: p, mode: m, hgo: hgo, dir: filepath.Join(dir, p.name), port: port}
			file := filepath.Join(dir, "out", p.name+"."+strings.Trim(strings.ReplaceAll(m, "/", "-"), ".-")+".jsonl")
			if err := w.to(file, n); err != nil {
				fmt.Fprintf(os.Stderr, "replay: %s, %s: %v\n", p.name, m, err)
				continue
			}
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		return errors.New("nothing was measured")
	}
	return summarize(files)
}

// walk goes through the history of one project in one mode.
type walk struct {
	project
	mode string
	hgo  string
	dir  string // repo, default, embeds and fresh are checkouts in it
	port int
}

func (w *walk) to(file string, n int) error {
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	defer f.Close()
	out := bufio.NewWriter(f)
	commits, err := w.commits()
	if err != nil {
		return err
	}
	steps, err := w.steps(commits, n)
	if err != nil {
		return err
	}
	fmt.Printf("%s, %s: %d commits change the program, of the last %d\n", w.name, w.mode, len(steps)-1, len(commits))
	var s subject
	if w.mode == "serve" {
		s = newServers(w)
	} else {
		s = newTests(w)
	}
	defer s.stop()
	if err := s.start(steps[0].commit); err != nil {
		fmt.Printf("%s %s does not start: %v\n", w.name, steps[0].commit[:9], err)
	}
	for i, st := range steps[1:] {
		began := time.Now()
		r := record{Project: w.name, Mode: w.mode, Commit: st.commit, Subject: st.subject, Kind: st.kind, Lines: st.lines}
		if st.kind == "modules" {
			// Every program has to start again for other modules.
			s.stop()
			if err := s.start(st.commit); err != nil {
				r.Default = outcome{What: failed, Reasons: []string{err.Error()}}
			}
		} else if r.Default, r.Embeds, err = w.save(s, steps[i].commit, st.commit); err != nil {
			r.Default = outcome{What: problem, Reasons: []string{err.Error()}}
			if err == errNotRunning {
				r.Default.What = failed
			}
			s.stop()
			if err := s.start(st.commit); err != nil {
				r.Default = outcome{What: failed, Reasons: []string{err.Error()}}
			}
		}
		if len(r.Default.Wrong)+len(r.Embeds.Wrong) > 0 {
			// What is wrong now would be after the next commits too.
			if err := s.start(st.commit); err != nil {
				return err
			}
		}
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		out.Write(append(b, '\n'))
		if err := out.Flush(); err != nil {
			return err
		}
		fmt.Printf("%s %s %-7s %-9s %-9s %5.1fs %.60s\n", w.name, st.commit[:9], st.kind, r.Default.What, r.Embeds.What, time.Since(began).Seconds(), st.subject)
		for _, o := range []outcome{r.Default, r.Embeds} {
			for _, x := range o.Wrong {
				fmt.Printf("  WRONG %s\n", strings.ReplaceAll(x, "\n", "\n  "))
			}
			if len(o.Wrong) > 0 && len(o.Startup) > 0 {
				fmt.Printf("  hgo said that they ran at startup: %s\n", strings.Join(o.Startup, ", "))
			}
		}
	}
	return nil
}

// save brings a commit to the program, which starts again at the one before if
// it had ended since.
func (w *walk) save(s subject, before, commit string) (usual, embeds outcome, err error) {
	usual, embeds, err = s.save(commit)
	if errors.Is(err, errEnded) {
		if err := s.start(before); err != nil {
			return usual, embeds, err
		}
		return s.save(commit)
	}
	return usual, embeds, err
}

var (
	// errNotRunning means that the commit before this one did not run.
	errNotRunning = errors.New("this is the first commit that runs again")
	// errEnded means that the tests crashed after the save before this one. With
	// many projects they do when they run twice in one process.
	errEnded = errors.New("the test program had ended")
)

// subject is the program in its two versions, without and with -live-embeds.
type subject interface {
	// start runs both as they were at commit.
	start(commit string) error
	// save brings commit to both. An error says that they have to start anew.
	save(commit string) (usual, embeds outcome, err error)
	stop()
}
