//go:build e2e

// Package e2e runs hgo against real programs: it starts them under `hgo run`,
// edits their source the way a developer would, and checks over HTTP that each
// change is live (or that hgo restarted or refused, when that is expected).
//
//	go test -tags e2e -v ./e2e                      # every test
//	go test -tags e2e -v -run TestServer ./e2e      # one program
//	GO=go1.25.14 go test -tags e2e ./e2e            # another toolchain
//
// The Go toolchain used for the programs is $GO, or the one running the test.
// It also builds hgo, unless $HOTGRAFT_E2E_HGO names an hgo to test: released
// ones are built with one version of Go and used with the others.
// Third-party programs are cloned at pinned commits into $HOTGRAFT_E2E_DIR
// (default: the user cache directory) and are left unmodified.
package e2e

import (
	"bufio"
	"debug/buildinfo"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// root is the hotgraft checkout.
var root = func() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Dir(wd)
}()

// goBin is the toolchain the programs are built and patched with.
func goBin() string {
	if g := os.Getenv("GO"); g != "" {
		return g
	}
	return filepath.Join(runtime.GOROOT(), "bin", "go"+exe)
}

// env is the environment for every command: never switch toolchains.
func env() []string { return append(os.Environ(), "GOTOOLCHAIN=local") }

var (
	hgoOnce sync.Once
	hgoPath string
	hgoErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if hgoPath != "" {
		os.RemoveAll(filepath.Dir(hgoPath))
	}
	os.Exit(code)
}

// hgo builds cmd/hgo once per test binary, in a folder TestMain removes.
func hgo(t *testing.T) string {
	t.Helper()
	if h := os.Getenv("HOTGRAFT_E2E_HGO"); h != "" {
		return h
	}
	hgoOnce.Do(func() {
		dir, err := os.MkdirTemp("", "hotgraft-e2e-")
		if err != nil {
			hgoErr = err
			return
		}
		hgoPath = filepath.Join(dir, "hgo"+exe)
		hgoErr = run(root, goBin(), "build", "-o", hgoPath, "./cmd/hgo")
	})
	if hgoErr != nil {
		t.Fatal(hgoErr)
	}
	return hgoPath
}

// hgoIsOlder reports whether hgo was built with an older minor version of Go
// than the programs of the tests.
func hgoIsOlder(t *testing.T) bool {
	t.Helper()
	info, err := buildinfo.ReadFile(hgo(t))
	if err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command(goBin(), "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	return version.Compare(version.Lang(info.GoVersion), version.Lang(strings.TrimSpace(string(out)))) < 0
}

func run(dir, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Dir, c.Env = dir, env()
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("%s %s: %v\n%s", name, strings.Join(args, " "), err, out)
	}
	return nil
}

// Session is one program running under `hgo run`.
type Session struct {
	t     *testing.T
	dir   string // the package hgo runs; edits are relative to it
	cmd   *exec.Cmd
	lines chan string
	log   *strings.Builder
	logMu sync.Mutex
	base  string // http://host:port

	// With -json, hgo's standard output is read here and not into lines.
	events chan string
	stdout io.Closer

	interrupt func(*os.Process) error
	stopOnce  sync.Once
}

// Start runs `hgo run <pkg> args...` in module dir and waits until hgo
// watches the program. The source files under dir/pkg are restored when the
// test ends, and the program is stopped.
func Start(t *testing.T, moduleDir, pkg, addr string, args ...string) *Session {
	t.Helper()
	return StartFlags(t, moduleDir, pkg, addr, nil, args...)
}

// StartFlags is Start with flags for hgo run itself (-tags, -ldflags, ...).
func StartFlags(t *testing.T, moduleDir, pkg, addr string, hgoFlags []string, args ...string) *Session {
	t.Helper()
	// -v: timings and code pool use, for the report.
	cmdArgs := append([]string{"run", "-v", "-go", goBin()}, strings.Fields(os.Getenv("HOTGRAFT_E2E_FLAGS"))...)
	cmdArgs = append(append(cmdArgs, hgoFlags...), pkg)
	cmd := exec.Command(hgo(t), append(cmdArgs, args...)...)
	newGroup(cmd)
	return startCmd(t, cmd, moduleDir, pkg, addr, interrupt)
}

// startCmd is StartFlags for a command that runs hgo in some way; stop makes
// it end.
func startCmd(t *testing.T, cmd *exec.Cmd, moduleDir, pkg, addr string, stop func(*os.Process) error) *Session {
	t.Helper()
	s := &Session{t: t, dir: filepath.Join(moduleDir, pkg), lines: make(chan string, 1024),
		log: new(strings.Builder), base: "http://" + addr, cmd: cmd, interrupt: stop}
	// Tests also edit other packages of the module (s.dir can be moved).
	checkClean(t, moduleDir)
	restoreSources(t, moduleDir)

	if s.cmd.Env == nil {
		s.cmd.Env = env()
	}
	// As a shell does: on macOS the temp folder is reached by a symbolic link.
	s.cmd.Dir, s.cmd.Env = moduleDir, append(s.cmd.Env, "PWD="+moduleDir)
	out, err := s.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(s.cmd.Args, "-json") {
		s.events, s.stdout = make(chan string, 1024), out
		go func(out io.Reader) {
			sc := bufio.NewScanner(out)
			for sc.Scan() {
				s.events <- sc.Text()
			}
			close(s.events)
		}(out)
		if out, err = s.cmd.StderrPipe(); err != nil {
			t.Fatal(err)
		}
	} else {
		s.cmd.Stderr = s.cmd.Stdout
	}
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			s.logMu.Lock()
			s.log.WriteString(sc.Text() + "\n")
			s.logMu.Unlock()
			s.lines <- sc.Text()
		}
		if err := sc.Err(); err != nil && !errors.Is(err, os.ErrClosed) { // closed: hgo ended
			s.logMu.Lock()
			fmt.Fprintf(s.log, "(reading hgo's output: %v)\n", err)
			s.logMu.Unlock()
		}
		close(s.lines)
	}()
	t.Cleanup(s.stop)
	// With an empty build cache or -a, this compiles the standard library.
	if _, ok := s.Wait(watchingLine, 10*time.Minute); !ok {
		t.Fatalf("program did not start:\n%s", s.Log())
	}
	s.waitServing()
	return s
}

// waitServing waits until the program answers HTTP requests.
func (s *Session) waitServing() {
	c := http.Client{Timeout: time.Second}
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if resp, err := c.Get(s.base + "/"); err == nil {
			resp.Body.Close()
			return
		}
	}
	s.t.Fatalf("program does not answer on %s:\n%s", s.base, s.Log())
}

// checkClean stops the test if the hotgraft checkout's examples have
// changes of their own: the tests edit them in place and restore them.
func checkClean(t *testing.T, dir string) {
	t.Helper()
	if dir != root {
		return
	}
	out, err := exec.Command("git", "-C", root, "status", "--porcelain", "--", "examples").Output()
	if err != nil {
		return // not a git checkout
	}
	if s := strings.TrimSpace(string(out)); s != "" {
		t.Fatalf("examples/ has uncommitted changes, which the tests would overwrite; commit or stash them:\n%s", s)
	}
}

// stop interrupts hgo and waits for it. It does nothing the second time.
func (s *Session) stop() { s.stopOnce.Do(s.end) }

func (s *Session) end() {
	if err := s.interrupt(s.cmd.Process); err != nil {
		s.t.Logf("killing hgo, no Ctrl-C: %v", err)
		_ = s.cmd.Process.Kill()
	}
	done := make(chan struct{})
	go func() { _ = s.cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = s.cmd.Process.Kill()
		<-done
		s.t.Errorf("hgo did not exit within 15s of SIGINT")
	}
	if s.t.Failed() {
		s.t.Logf("hgo output:\n%s", s.Log())
	}
}

// Log is everything hgo and the program printed so far.
func (s *Session) Log() string {
	s.logMu.Lock()
	defer s.logMu.Unlock()
	return s.log.String()
}

// Wait returns the next output line matching re.
func (s *Session) Wait(re *regexp.Regexp, timeout time.Duration) (string, bool) {
	deadline := time.After(timeout)
	for {
		select {
		case line, ok := <-s.lines:
			if !ok {
				return "", false
			}
			if re.MatchString(line) {
				return line, true
			}
		case <-deadline:
			return "", false
		}
	}
}

// Verdict is what hgo did with a save.
type Verdict string

const (
	Patched  Verdict = "patched"
	Restart  Verdict = "restart"
	NoChange Verdict = "no change"
	Refused  Verdict = "refused" // compile error or other refusal; the program keeps running
	Missed   Verdict = "not noticed"
)

// hgo's status lines are "hgo <mark> <text>"; ✗ marks every error.
var (
	watchingLine = regexp.MustCompile(`^hgo ● watching`)
	verdictLine  = regexp.MustCompile(`^hgo (✓ patched|↻ restarting|· saved, no (function bodies|embedded file) changed|✗ ).*`)
)

// Verdict waits for hgo's answer to a save; after a restart it also waits
// until the new program is watched.
func (s *Session) Verdict() (Verdict, string) {
	line, ok := s.Wait(verdictLine, 2*time.Minute)
	switch {
	case !ok:
		return Missed, ""
	case strings.HasPrefix(line, "hgo ✓"):
		return Patched, strings.TrimPrefix(line, "hgo ✓ ")
	case strings.HasPrefix(line, "hgo ↻"):
		if _, ok := s.Wait(watchingLine, 3*time.Minute); !ok {
			s.t.Fatalf("program did not come back after a restart:\n%s", s.Log())
		}
		s.waitServing()
		return Restart, ""
	case strings.HasPrefix(line, "hgo ·"):
		return NoChange, ""
	}
	return Refused, strings.TrimPrefix(line, "hgo ✗ ")
}

// Get fetches path and returns the status, headers and body (status 0 when
// the request fails).
func (s *Session) Get(path string) (int, http.Header, string) {
	c := http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(s.base + path)
	if err != nil {
		return 0, nil, err.Error()
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

// Body is Get's body.
func (s *Session) Body(path string) string { _, _, b := s.Get(path); return b }

// JSON decodes path's body into a map (empty on error).
func (s *Session) JSON(path string) map[string]any {
	m := map[string]any{}
	_ = json.Unmarshal([]byte(s.Body(path)), &m)
	return m
}

// Replace is one text replacement in a file of the watched package.
type Replace struct{ File, Old, New string }

// Save applies the replacements (or undoes them) as one atomic save per file,
// the way most editors save.
func (s *Session) Save(rs []Replace, undo bool) {
	s.t.Helper()
	files := map[string]string{}
	var order []string
	for _, r := range rs {
		p := filepath.Join(s.dir, r.File)
		src, ok := files[p]
		if !ok {
			b, err := os.ReadFile(p)
			if err != nil {
				s.t.Fatal(err)
			}
			src = string(b)
			order = append(order, p)
		}
		old, new := r.Old, r.New
		if undo {
			old, new = new, old
		}
		if strings.Contains(src, "\r\n") {
			// A Windows checkout: edit with the file's own line endings,
			// as an editor there would.
			old = strings.ReplaceAll(old, "\n", "\r\n")
			new = strings.ReplaceAll(new, "\n", "\r\n")
		}
		if n := strings.Count(src, old); n != 1 {
			s.t.Fatalf("%s: text to replace found %d times, want 1: %q", r.File, n, old)
		}
		files[p] = strings.Replace(src, old, new, 1)
	}
	writeTogether(s.t, s.cmd.Process, order, files)
}

func writeAtomic(t *testing.T, path, data string) {
	t.Helper()
	writeTogether(t, nil, []string{path}, map[string]string{path: data})
}

// writeTogether saves files, in this order, as one save. hgo takes a pause of
// 20ms for the end of one, and a busy CI machine easily makes that: ext4 may
// write a file to the disk before it replaces another, which took 300ms there.
// So hgo, if there is more than one file, does not run until all are in place.
func writeTogether(t *testing.T, hgo *os.Process, order []string, files map[string]string) {
	t.Helper()
	const tmp = ".e2e-tmp"
	for _, path := range order {
		if err := os.WriteFile(path+tmp, []byte(files[path]), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(order) > 1 {
		defer pause(t, hgo)()
	}
	for _, path := range order {
		err := os.Rename(path+tmp, path)
		// Windows does not replace a file while someone, such as hgo, reads it.
		for i := 0; err != nil && runtime.GOOS == "windows" && i < 100; i++ {
			time.Sleep(10 * time.Millisecond)
			err = os.Rename(path+tmp, path)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// restoreSources puts every .go file under dir back as it was when the test
// ends, whatever happened. In the hotgraft checkout that is only for examples/,
// which has no other changes (checkClean): someone may work on the rest.
func restoreSources(t *testing.T, dir string) {
	if dir == root {
		dir = filepath.Join(root, "examples")
	}
	orig := map[string][]byte{}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git") {
			return filepath.SkipDir
		}
		if err == nil && !d.IsDir() && strings.HasSuffix(p, ".go") {
			orig[p], _ = os.ReadFile(p)
		}
		return nil
	})
	t.Cleanup(func() {
		// Files a test created are removed.
		_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if err == nil && d.IsDir() && (d.Name() == "node_modules" || d.Name() == ".git") {
				return filepath.SkipDir
			}
			if _, had := orig[p]; err == nil && !d.IsDir() && strings.HasSuffix(p, ".go") && !had {
				_ = os.Remove(p)
			}
			return nil
		})
		for p, b := range orig {
			if cur, _ := os.ReadFile(p); string(cur) != string(b) {
				_ = os.WriteFile(p, b, 0o644)
			}
		}
	})
}

// Edit is one change a developer might save, and what should happen.
type Edit struct {
	Name  string
	Saves []Replace
	Want  Verdict     // Patched, Restart, NoChange or Refused
	Also  Verdict     // optional second acceptable verdict (e.g. a package that needs init only on some Go versions)
	Check func() bool // after the save: is the change visible? (nil: nothing to check)
	State func() int  // optional: a counter that must keep growing across a patch (-1: unknown)
	// OwnState: the edit changes what the test's usual State measures, so
	// it is not checked.
	OwnState bool
}

// result is one row of the report.
type result struct {
	name, want, got, visible, state, revert, detail string
	ok                                              bool
}

// RunEdits applies each edit as a subtest: save, wait for the verdict, check,
// revert, wait for the revert's verdict. With $HOTGRAFT_E2E_REPORT set, a
// markdown table of the results is written there.
func RunEdits(t *testing.T, s *Session, edits []Edit) {
	var rows []result
	for _, e := range edits {
		t.Run(e.Name, func(t *testing.T) {
			s.t = t
			before := -1
			if e.State != nil {
				before = e.State()
			}
			s.Save(e.Saves, false)
			got, detail := s.Verdict()
			r := result{name: e.Name, want: string(e.Want), got: string(got), detail: detail}
			if e.Check != nil && (got == Patched || got == Restart) {
				r.visible = "no"
				if e.Check() {
					r.visible = "yes"
				}
			}
			if e.State != nil {
				after := e.State()
				switch {
				case got == Restart:
					r.state = "lost (restart)"
				case before >= 0 && after > before:
					r.state = "kept"
				default:
					r.state = fmt.Sprintf("? (%v -> %v)", before, after)
					if got == Patched {
						t.Errorf("state was not kept across the patch: %v -> %v", before, after)
					}
				}
			}
			s.Save(e.Saves, true)
			back, _ := s.Verdict()
			r.revert = string(back)
			r.ok = got == e.Want || (e.Also != "" && got == e.Also)
			rows = append(rows, r)

			if got != e.Want && (e.Also == "" || got != e.Also) {
				t.Errorf("hgo: %s %s, want %s", got, detail, e.Want)
			}
			if r.visible == "no" {
				t.Errorf("the change is not visible")
			}
			if back == Missed || back == Refused {
				t.Errorf("revert: %s", back)
			}
			if !t.Failed() {
				t.Logf("%s %s", got, detail)
			}
		})
	}
	s.t = t
	if os.Getenv("HOTGRAFT_E2E_TIMES") != "" {
		for _, l := range regexp.MustCompile(`(?m)^(hgo ✓ patched|      \S+: compile) .*$`).FindAllString(s.Log(), -1) {
			t.Log(l)
		}
	}
	if m := regexp.MustCompile(`code pool (\d+) KiB`).FindAllStringSubmatch(s.Log(), -1); m != nil {
		t.Logf("%d patches applied; code pool in use: %s KiB", len(m), m[len(m)-1][1])
	}
	if p := os.Getenv("HOTGRAFT_E2E_REPORT"); p != "" {
		writeReport(t, p, rows)
	}
}

func writeReport(t *testing.T, path string, rows []result) {
	var b strings.Builder
	b.WriteString("| Edit | Expected | Result | Change visible | State | Revert | Detail |\n|---|---|---|---|---|---|---|\n")
	good := 0
	for _, r := range rows {
		if (r.got == r.want || r.ok) && r.visible != "no" {
			good++
		}
		cells := []string{r.name, r.want, r.got, r.visible, r.state, r.revert, r.detail}
		for i := range cells {
			cells[i] = strings.ReplaceAll(cells[i], "|", `\|`)
		}
		b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
	}
	fmt.Fprintf(&b, "\n%d/%d as expected.\n", good, len(rows))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	fmt.Fprintf(f, "## %s\n\n%s\n", t.Name(), b.String())
}

// freeAddr returns a free 127.0.0.1 address for a program that starts later,
// and perhaps again. No other test gets it. Its port is below those that the
// system gives to connections, which could take it in the meantime.
func freeAddr(t *testing.T) string {
	t.Helper()
	const low, high = 10000, 32000
	nextPort.Do(func() { nextPort.n.Store(uint32(rand.IntN(high - low))) }) // other tests may run too
	for range high - low {
		addr := fmt.Sprintf("127.0.0.1:%d", low+nextPort.n.Add(1)%(high-low))
		if l, err := net.Listen("tcp", addr); err == nil {
			l.Close()
			return addr
		}
	}
	t.Fatal("no free port")
	return ""
}

var nextPort struct {
	sync.Once
	n atomic.Uint32
}
