//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// testSession is one hgo test.
type testSession struct {
	t    *testing.T
	dir  string
	cmd  *exec.Cmd
	done chan struct{}

	mu  sync.Mutex
	out bytes.Buffer // standard output and error
	pos int          // what was looked at
}

func (s *testSession) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.out.Write(p)
}

// startTests runs hgo test in a module with files.
func startTests(t *testing.T, files map[string]string, args ...string) *testSession {
	t.Helper()
	dir := t.TempDir()
	if files["go.mod"] == "" {
		files["go.mod"] = "module example.com/app\n\ngo 1.25\n"
	}
	writeFiles(t, dir, files)
	s := &testSession{t: t, dir: dir, done: make(chan struct{})}
	s.cmd = exec.Command(hgo(t), append([]string{"test", "-go", goBin()}, args...)...)
	s.cmd.Dir, s.cmd.Env, s.cmd.Stdout, s.cmd.Stderr = dir, env(), s, s
	newGroup(s.cmd)
	if err := s.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = s.cmd.Wait()
		close(s.done)
	}()
	t.Cleanup(func() {
		s.stop()
		if t.Failed() {
			t.Logf("output of hgo test:\n%s", s.out.String())
		}
	})
	return s
}

// until waits for a line that matches, and returns all from the last such
// call on, with that line.
func (s *testSession) until(line string) string {
	s.t.Helper()
	re := regexp.MustCompile("(?m)" + line + ".*\n")
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		s.mu.Lock()
		text := s.out.String()[s.pos:]
		if m := re.FindStringIndex(text); m != nil {
			s.pos += m[1]
			s.mu.Unlock()
			return text[:m[1]]
		}
		s.mu.Unlock()
	}
	s.t.Fatalf("no %q in the output%s", line, s.activity())
	return ""
}

// activity tells, on Linux, whether hgo still looks at the files, which it does
// many times a second. It goes to sleep after each time.
func (s *testSession) activity() string {
	sleeps := func() (n int) {
		files, _ := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/status", s.cmd.Process.Pid))
		for _, f := range files {
			data, _ := os.ReadFile(f)
			_, count, _ := strings.Cut(string(data), "\nvoluntary_ctxt_switches:")
			count, _, _ = strings.Cut(count, "\n")
			i, _ := strconv.Atoi(strings.TrimSpace(count))
			n += i
		}
		return n
	}
	was := sleeps()
	if was == 0 {
		return ""
	}
	time.Sleep(2 * time.Second)
	return fmt.Sprintf("; hgo's threads went to sleep %d times in the last 2s", sleeps()-was)
}

const resultLine = "^(ok  |FAIL)\t"

// save saves files, and deletes those without contents.
func (s *testSession) save(files map[string]string) {
	s.t.Helper()
	var gone, order []string
	paths := map[string]string{}
	for _, f := range slices.Sorted(maps.Keys(files)) {
		file := filepath.Join(s.dir, f)
		if files[f] == "" {
			gone = append(gone, file)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			s.t.Fatal(err)
		}
		order, paths[file] = append(order, file), files[f]
	}
	writeTogether(s.t, s.cmd.Process, order, paths)
	for _, file := range gone {
		if err := os.Remove(file); err != nil {
			s.t.Fatal(err)
		}
	}
}

// run saves files, waits for the result of the run after that, and checks that
// it passed or not, and that each of wants is in the output.
func (s *testSession) run(name string, files map[string]string, pass bool, wants ...string) string {
	s.t.Helper()
	s.save(files)
	out := s.until(resultLine)
	if got := strings.Contains(out, "\nok  \t") || strings.HasPrefix(out, "ok  \t"); got != pass {
		s.t.Fatalf("%s: passed %v, want %v:\n%s", name, got, pass, out)
	}
	for _, w := range wants {
		not := strings.HasPrefix(w, "!")
		if strings.Contains(out, strings.TrimPrefix(w, "!")) == not {
			s.t.Errorf("%s: want %q:\n%s", name, w, out)
		}
	}
	return out
}

// stop ends hgo as Ctrl-C does, and returns its exit code.
func (s *testSession) stop() int {
	select {
	case <-s.done:
		return s.cmd.ProcessState.ExitCode()
	default:
	}
	if err := interrupt(s.cmd.Process); err != nil {
		s.t.Logf("killing hgo test, no Ctrl-C: %v", err)
		_ = s.cmd.Process.Kill()
	}
	select {
	case <-s.done:
	case <-time.After(45 * time.Second):
		_ = s.cmd.Process.Kill()
		<-s.done
		s.t.Error("hgo test did not exit within 45s of SIGINT")
	}
	return s.cmd.ProcessState.ExitCode()
}

// TestHgoTestRemovedPackage deletes a package that only tests import, together
// with the import.
func TestHgoTestRemovedPackage(t *testing.T) {
	test := func(imp, want string) string {
		return "package app_test\n\nimport (\n\t\"testing\"\n\n\t\"example.com/app\"\n" + imp + ")\n\nfunc TestGet(t *testing.T) {\n\tif got := app.Get(); got != " + want + " {\n\t\tt.Fatal(got)\n\t}\n}\n"
	}
	app := func(v string) string { return "package app\n\nfunc Get() string { return \"" + v + "\" }\n" }
	s := startTests(t, map[string]string{
		"app.go":                app("v1"),
		"app_test.go":           test("\t\"example.com/app/internal/want\"\n", "want.V()"),
		"internal/want/want.go": "package want\n\nfunc V() string { return \"v1\" }\n",
	})
	s.until(resultLine)
	removePackage(t, s.cmd.Process, s.dir, "internal", map[string]string{"app_test.go": test("", `"v1"`)})
	if out := s.until(resultLine + "|^hgo ✗"); !strings.Contains(out, "ok  \t") {
		t.Fatalf("without the package:\n%s", out)
	}
	s.run("the save after that", map[string]string{"app.go": app("v2")}, false, `v2`)
	s.run("put right", map[string]string{"app_test.go": test("", `"v2"`)}, true)
}

const storeGo = `package store

var data = map[string]int{}

// Setups counts what TestMain set up.
var Setups int

func Seed() { data["a"] = 1; Setups++ }

func Get(k string) int { return data[k] }

func Double(n int) int { return n + n }
`

const storeTest = `package store

import (
	"fmt"
	"os"
	"testing"
)

var runs int

func TestMain(m *testing.M) {
	fmt.Println("setup")
	Seed()
	code := m.Run()
	fmt.Println("teardown", code)
	os.Exit(code)
}

func TestGet(t *testing.T) {
	runs++
	fmt.Println("run", runs, "setup", Setups)
	if Get("a") != 1 {
		t.Error("no a")
	}
}

func TestDouble(t *testing.T) {
	if n := Double(2); n != 4 {
		t.Errorf("Double(2) = %d", n)
	}
}
`

const storeExt = `package store_test

import (
	"fmt"
	"testing"

	"example.com/app/store"
)

func TestOutside(t *testing.T) {
	if n := store.Double(3); n != 6 {
		t.Errorf("Double(3) = %d", n)
	}
}

func ExampleDouble() {
	fmt.Println(store.Double(5))
	// Output: 10
}
`

func TestHgoTest(t *testing.T) {
	s := startTests(t, map[string]string{"store/store.go": storeGo, "store/store_test.go": storeTest, "store/ext_test.go": storeExt}, "./store", "-v")
	s.run("first run", nil, true, "setup\n", "run 1 setup 1\n", "--- PASS: TestGet", "--- PASS: TestDouble", "--- PASS: TestOutside", "--- PASS: ExampleDouble")

	code := strings.Replace(storeGo, "n + n", "n * 3", 1)
	s.run("a function", map[string]string{"store/store.go": code}, false, "patched store.Double", "run 2 setup 1\n",
		"store_test.go:29: Double(2) = 6", "ext_test.go:12: Double(3) = 9", "got:\n15\nwant:\n10\n", "!teardown")
	s.run("fixed", map[string]string{"store/store.go": storeGo}, true, "patched store.Double", "run 3 setup 1\n")

	tests := strings.Replace(storeTest, "n != 4", "n != 5", 1)
	s.run("a test", map[string]string{"store/store_test.go": tests}, false, "patched store.TestDouble", "run 4 setup 1\n", "store_test.go:29: Double(2) = 4")
	// One that moved is not reported as patched, but names the right line.
	tests = strings.Replace(tests, "var runs int\n", "// runs counts.\n//\n// It does.\nvar runs int\n", 1)
	tests = strings.Replace(tests, `"run", runs`, `"run", runs, "of"`, 1)
	s.run("lines before a test", map[string]string{"store/store_test.go": tests}, false, "patched store.TestGet ·", "run 5 of setup 1\n", "store_test.go:32: Double(2) = 4")
	tests = strings.Replace(tests, "n != 5", "n != 4", 1) + "\nfunc TestNew(t *testing.T) { t.Log(\"new, with\", helper()) }\n\nfunc helper() string { return \"help\" }\n"
	s.run("a new test", map[string]string{"store/store_test.go": tests}, true, "the list of tests", "--- PASS: TestNew", "store_test.go:36: new, with help", "run 6 of setup 1\n")
	ext := strings.Replace(storeExt, "// Output: 10", "// Output: 11", 1)
	s.run("the output of an example", map[string]string{"store/ext_test.go": ext}, false, "got:\n10\nwant:\n11\n", "run 7 of setup 1\n")
	s.run("a test file less", map[string]string{"store/ext_test.go": ""}, true, "!TestOutside", "!restarting", "run 8 of setup 1\n")
	more := strings.NewReplacer("Outside", "Again", "ExampleDouble", "ExampleGet").Replace(storeExt)
	if out := s.run("order", map[string]string{"store/ext_test.go": storeExt}, true); strings.Index(out, "PASS: TestOutside") < strings.Index(out, "PASS: TestNew") {
		t.Errorf("go test has the external tests after the others:\n%s", out)
	}
	s.run("a new test file", map[string]string{"store/more_test.go": more}, true, "--- PASS: TestAgain", "--- PASS: TestOutside", "run 10 of setup 1\n")

	// What ran before the tests cannot be patched.
	code = strings.Replace(storeGo, `data["a"] = 1`, `data["a"] = 2`, 1)
	s.run("the setup", map[string]string{"store/store.go": code}, false, "runs only once: store.Seed, for store.TestMain", "teardown 0\n", "setup\n", "run 1 of setup 1\n", "no a")
	s.run("fixed again", map[string]string{"store/store.go": storeGo}, true, "restarting", "teardown 1\n", "run 1 of setup 1\n")
	tests = strings.Replace(tests, "\tSeed()\n", "\tSeed()\n\tSeed()\n", 1)
	s.run("TestMain", map[string]string{"store/store_test.go": tests}, true, "runs only once: store.TestMain", "run 1 of setup 2\n")

	// A save that restarts any program.
	code = strings.Replace(storeGo, "map[string]int{}", "map[string]int{\"b\": 3}", 1)
	s.run("a variable", map[string]string{"store/store.go": code}, true, "initial value changed, and store.Seed, which runs only once, may have used the old one: store.data", "run 1 of setup 2\n")

	// With room on the stack: see withRoom in the agent's tests.
	bad := strings.Replace(tests, "runs++", "var room [32 << 10]byte; var p *int; *p = int(room[copy(room[:], t.Name())])", 1)
	out := s.run("a panic", map[string]string{"store/store_test.go": bad}, false, "patched store.TestGet", "--- FAIL: TestGet", "nil pointer dereference", "store_test.go:24")
	if strings.Contains(out, "teardown") {
		t.Errorf("a panic: TestMain went on:\n%s", out)
	}
	s.run("without it", map[string]string{"store/store_test.go": tests}, true, "building", "run 1 of setup 2\n")

	// A mistake: nothing runs until it is gone.
	s.pos = s.out.Len()
	save := map[string]string{"store/store_test.go": strings.Replace(tests, "helper()) }", "helpre()) }", 1)}
	writeAtomic(t, filepath.Join(s.dir, "store/store_test.go"), save["store/store_test.go"])
	s.until(`^      store.store_test\.go:\d+:\d+: undefined: helpre`)
	out = s.run("the mistake fixed", map[string]string{"store/store_test.go": strings.Replace(tests, "new, with", "newer, with", 1)}, true, "newer, with help", "run 2 of setup 2\n")
	if strings.Contains(out, "building") {
		t.Errorf("a compile error restarted the program:\n%s", out)
	}
	if code := s.stop(); code != 0 {
		t.Errorf("exit code %d after a run that passed", code)
	}
	if rest := s.out.String()[s.pos:]; !strings.Contains(rest, "teardown 0\n") {
		t.Errorf("Ctrl-C did not let TestMain go on: %q", rest)
	}
}

// TestHgoTestExit has the other exit codes, and programs that end early.
func TestHgoTestExit(t *testing.T) {
	file := func(body, more string) map[string]string {
		return map[string]string{"a_test.go": "package app\n\nimport (\n\t\"os\"\n\t\"testing\"\n\t\"time\"\n)\n\nvar _ = os.Exit\nvar _ = time.Now\n\nfunc TestA(t *testing.T) {\n\t" + body + "\n}\n" + more}
	}
	t.Run("fails", func(t *testing.T) {
		s := startTests(t, file(`t.Error("bad")`, ""))
		s.run("first run", nil, false, "--- FAIL: TestA", "a_test.go:13: bad", "exit status 1\nFAIL\t")
		if code := s.stop(); code != 1 {
			t.Errorf("exit code %d", code)
		}
	})
	t.Run("does not compile", func(t *testing.T) {
		s := startTests(t, file(`t.Eror("bad")`, ""))
		s.run("first build", nil, false, "a_test.go:13:4: t.Eror undefined", "FAIL\texample.com/app [build failed]")
		s.run("fixed", file("", ""), true)
		s.run("os.Exit", file("os.Exit(3)", ""), false, "exit status 3")
		s.run("after that", file(`t.Log("x")`, ""), true, "building")
		s.run("after the tests", file(`go func() { time.Sleep(300 * time.Millisecond); os.Exit(4) }()`, ""), true)
		s.until("the test program ended after the run: exit status 4")
		s.run("after that too", file(`t.Log("y")`, ""), true, "building")
		s.run("package initialization", file("", "\nfunc init() { panic(\"early\") }\n"), false, "initialization changed", "panic: early")
		s.run("fixed again", file("", ""), true, "building")
	})
	t.Run("timeout", func(t *testing.T) {
		s := startTests(t, file(`time.Sleep(time.Hour)`, ""), "-timeout=1s")
		s.run("first run", nil, false, "panic: test timed out after 1s", "TestA")
		s.run("fixed", file("", ""), true)
		for range 3 { // the time is for each run
			time.Sleep(500 * time.Millisecond)
			s.run("again", file(`t.Log("`+fmt.Sprint(time.Now().UnixNano())+`")`, ""), true)
		}
	})
	t.Run("interrupted", func(t *testing.T) {
		s := startTests(t, file(`println("in"); time.Sleep(time.Hour)`, ""))
		s.until("^in$")
		t0 := time.Now()
		if code := s.stop(); code != 1 || time.Since(t0) > 4*time.Second {
			t.Errorf("exit code %d after %v", code, time.Since(t0))
		}
	})
}

// TestHgoTestOnce: what sync.Once and its relatives ran is not run again.
func TestHgoTestOnce(t *testing.T) {
	prog := func(a, b, c, d, e string) map[string]string {
		return map[string]string{"a.go": `package app

import "sync"

var once sync.Once
var conn string

func open(name string) string { return name + "` + a + `" }

func Conn(name string) string {
	once.Do(func() { conn = open(name) })
	return conn
}

var table = sync.OnceValue(build)

func build() string { return part() }

func part() string { return "` + b + `" }

var start = begin()

func begin() string { return "` + c + `" }

func Handler() func() string { return func() string { return "` + d + `" } }
`, "a_test.go": `package app

import "testing"

var handler func() string

func TestMain(m *testing.M) {
	handler = Handler()
	func() { m.Run() }()
}

func TestA(t *testing.T) { t.Log(Conn("n"), table(), start, handler(), "` + e + `") }
`}
	}
	s := startTests(t, prog("a", "b", "c", "d", "e"), "-v")
	s.run("first run", nil, true, "na b c d e")
	s.run("a test", prog("a", "b", "c", "d", "e2"), true, "na b c d e2", "patched app.TestA ·")
	s.run("called in sync.Once.Do", prog("a2", "b", "c", "d", "e2"), true, "na2 b c d e2", "runs only once: app.open, for app.Conn.func1")
	s.run("called in sync.OnceValue", prog("a2", "b2", "c", "d", "e2"), true, "na2 b2 c d e2", "runs only once: app.part, for app.build")
	s.run("called for a variable", prog("a2", "b2", "c2", "d", "e2"), true, "na2 b2 c2 d e2", "runs only once: app.begin, for app.init")
	s.run("a closure made in TestMain", prog("a2", "b2", "c2", "d2", "e2"), true, "na2 b2 c2 d2 e2", "runs only once: app.Handler.func1, for app.Handler")
}

// TestHgoTestProcess: a test sees what it sees under go test.
func TestHgoTestProcess(t *testing.T) {
	files := func(v string) map[string]string {
		return map[string]string{"p/a.go": "package p\n", "p/a_test.go": `package p

import (
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

type local struct{}

var custom = flag.String("custom", "", "")

func TestEnv(t *testing.T) {
	wd, _ := os.Getwd()
	in, err := io.ReadAll(os.Stdin)
	_, file, _, _ := runtime.Caller(0)
	t.Log("` + v + `", filepath.Base(wd), os.Getenv("PWD") == wd, len(in), err, testing.Testing(), testing.Short(), filepath.Base(os.Args[0]), *custom, flag.Args())
	t.Log(filepath.Base(file), filepath.Dir(file) == filepath.FromSlash(wd), reflect.TypeFor[local]())
	n := runtime.NumGoroutine()
	for range 50 { // those of the round before may still be ending
		time.Sleep(5 * time.Millisecond)
		n = min(n, runtime.NumGoroutine())
	}
	buf := make([]byte, 1<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])
	t.Log(n, "goroutines,", strings.Count(stacks, "goroutine "), "stacks", strings.Contains(stacks, "hotgraftServe") || strings.Contains(stacks, "agent.serve"), strings.Contains(strings.Join(os.Environ(), " "), "HOTGRAFT_TEST"))
	goBin, err := exec.LookPath("go")
	t.Log(goBin, err, runtime.GOROOT(), os.Getenv("GOTOOLCHAIN"), os.Getenv("GOFLAGS"))
	if os.Getenv("AGAIN") == "" {
		c := exec.Command(os.Args[0], "-test.run=TestEnv", "-test.v")
		c.Env = append(os.Environ(), "AGAIN=1")
		out, err := c.CombinedOutput()
		t.Log("again:", err, strings.Contains(string(out), "--- PASS: TestEnv"))
	}
}

func TestParallel(t *testing.T) {
	for range 3 {
		t.Run("sub", func(t *testing.T) { t.Parallel(); t.Cleanup(func() {}) })
	}
}
`}
	}
	args := []string{"-short", "-v", "-count=2", "./p"}
	s := startTests(t, files("v1"), append(args, "-args", "-custom=c", "x", "y")...)
	c := exec.Command(goBin(), append(append([]string{"test"}, args...), "-args", "-custom=c", "x", "y")...)
	c.Dir, c.Env = s.dir, env()
	want, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("go test: %v\n%s", err, want)
	}
	got := s.run("first run", nil, true)
	compareOutput(t, "first run", got, string(want))
	got = s.run("a patch", files("v2"), true)
	compareOutput(t, "a patch", got, strings.ReplaceAll(string(want), " v1 ", " v2 "))
}

var (
	elapsed = regexp.MustCompile(`\d+\.\d+s|\(cached\)`)
	number  = regexp.MustCompile(`#\d\d\b`) // of subtests with the same name
	hgoLine = regexp.MustCompile(`(?m)^(hgo .*|      .*)\n`)
)

// compareOutput compares outputs of go test, but for the times, the order of
// parallel subtests with the same name, and what hgo says.
func compareOutput(t *testing.T, name, got, want string) {
	t.Helper()
	clean := func(s string) string {
		return strings.TrimSpace(number.ReplaceAllString(elapsed.ReplaceAllString(hgoLine.ReplaceAllString(s, ""), "TIME"), ""))
	}
	if got, want := clean(got), clean(want); got != want {
		t.Errorf("%s:\n%s\nwant:\n%s", name, got, want)
	}
}

func TestHgoTestOutput(t *testing.T) {
	files := func(want string) map[string]string {
		return map[string]string{"a/a_test.go": `package a_test

import (
	"fmt"
	"os"
	"testing"
)

func TestA(t *testing.T) {
	fmt.Println("printed")
	t.Log("logged")
	fmt.Fprint(os.Stderr, "no newline")
}

func TestB(t *testing.T) {
	t.Run("sub test", func(t *testing.T) { t.Skip("later") })
	if s := fmt.Sprint(1); s != "` + want + `" {
		t.Fatal("got", s)
	}
}

func FuzzC(f *testing.F) {
	f.Add("seed")
	f.Fuzz(func(t *testing.T, s string) { t.Log(s) })
}

func BenchmarkD(b *testing.B) {}
`}
	}
	for _, args := range [][]string{{"-C=a"}, {"./a"}, {"-v", "./a"}, {"./a", "-run=None"}, {"-C=a", "-v", "-run", "TestB/sub"}, {"-json", "./a"}, {"-C=a", "-json"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			s := startTests(t, files("1"), args...)
			real := func() string {
				c := exec.Command(goBin(), append([]string{"test"}, args...)...)
				c.Dir, c.Env = s.dir, env()
				out, _ := c.CombinedOutput()
				return string(out)
			}
			jsonMode := slices.Contains(args, "-json")
			run := func(name string, save map[string]string) {
				t.Helper()
				want := ""
				if save != nil {
					s.save(save) // for go test too
				}
				want = real()
				if jsonMode {
					line := `^\{.*"Action":"(pass|fail)","Package":"example.com/app/a","Elapsed"`
					compareOutput(t, name, events(t, s.until(line)), events(t, want))
					return
				}
				got := s.until(resultLine)
				if strings.HasSuffix(want, "\nFAIL\n") {
					got += s.until("^FAIL$")
				}
				compareOutput(t, name, got, want)
			}
			run("first run", nil)
			run("failing", files("2"))
			run("passing", files("1"))
		})
	}
}

// events makes text of JSON events, without their times.
func events(t *testing.T, out string) string {
	t.Helper()
	var sb strings.Builder
	for l := range strings.Lines(out) {
		if !strings.HasPrefix(l, "{") {
			continue
		}
		e := map[string]any{}
		if err := json.Unmarshal([]byte(l), &e); err != nil {
			t.Errorf("%v in %q", err, l)
		}
		delete(e, "Time")
		delete(e, "Elapsed")
		data, _ := json.Marshal(e)
		sb.Write(append(data, '\n'))
	}
	return sb.String()
}

// TestHgoTestMainPackage tests a program: nothing can import package main.
func TestHgoTestMainPackage(t *testing.T) {
	prog := func(v string) string {
		return "package main\n\nimport \"fmt\"\n\ntype config struct{ main string }\n\nfunc main() {\n\tfmt.Println(\"main " + v + "\", greet())\n}\n\nfunc greet() string { return \"" + v + "\" }\n"
	}
	test := func(want string) string {
		return "package main\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif got := greet(); got != \"" + want + "\" {\n\t\tt.Errorf(\"%T %s\", config{main: \"x\"}, got)\n\t}\n}\n\nfunc Example_main() {\n\tmain()\n\t// Output: main v1 v1\n}\n"
	}
	s := startTests(t, map[string]string{"cmd/app/main.go": prog("v1"), "cmd/app/main_test.go": test("v1"),
		"cmd/app/more_test.go": "package main_test\n\nimport \"testing\"\n\nfunc TestMore(t *testing.T) {}\n"}, "./cmd/app", "-v")
	s.run("first run", nil, true, "--- PASS: TestGreet", "--- PASS: Example_main", "--- PASS: TestMore", "ok  \texample.com/app/cmd/app\t")
	s.run("the program", map[string]string{"cmd/app/main.go": prog("v2")}, false, "main_test.go:7: main.config v2", "got:\nmain v2 v2\nwant:\nmain v1 v1", "patched main.greet")
	s.run("the test", map[string]string{"cmd/app/main_test.go": strings.Replace(test("v2"), "Output: main v1 v1", "Output: main v2 v2", 1)}, true, "patched")
}

// TestHgoTestEmbed has files that test files embed.
func TestHgoTestEmbed(t *testing.T) {
	file := func(pkg, name string) string {
		return "package " + pkg + "\n\nimport (\n\t\"embed\"\n\t\"testing\"\n)\n\n//go:embed testdata/*.txt\nvar files embed.FS\n\nfunc Test" + name + "(t *testing.T) {\n\tents, _ := files.ReadDir(\"testdata\")\n\tdata, err := files.ReadFile(\"testdata/a.txt\")\n\tt.Log(\"" + name + "\", len(ents), string(data), err)\n}\n"
	}
	s := startTests(t, map[string]string{"in_test.go": file("app", "In"), "out_test.go": file("app_test", "Out"), "testdata/a.txt": "one"}, "-v")
	s.run("first run", nil, true, "In 1 one <nil>", "Out 1 one <nil>")
	s.run("a test", map[string]string{"out_test.go": file("app_test", "Out2")}, true, "patched", "In 1 one <nil>", "Out2 1 one <nil>")
	s.run("a file", map[string]string{"testdata/a.txt": "two"}, true, "embedded file changed", "In 1 two <nil>", "Out2 1 two <nil>")
	s.run("a new file", map[string]string{"testdata/b.txt": "b"}, true, "embedded file added", "In 2 two <nil>", "Out2 2 two <nil>")
}

// TestHgoTestEmbedLive is TestHgoTestEmbed with -live-embeds: the next run of the
// tests has the new files, in the same process.
func TestHgoTestEmbedLive(t *testing.T) {
	file := func(pkg, name string) string {
		return "package " + pkg + "\n\nimport (\n\t\"embed\"\n\t\"testing\"\n)\n\n//go:embed testdata/*.txt\nvar files embed.FS\n\nvar runs int\n\nfunc Test" + name + "(t *testing.T) {\n\truns++\n\tents, _ := files.ReadDir(\"testdata\")\n\tdata, err := files.ReadFile(\"testdata/a.txt\")\n\tt.Log(\"" + name + "\", len(ents), string(data), err, runs)\n}\n"
	}
	s := startTests(t, map[string]string{"in_test.go": file("app", "In"), "out_test.go": file("app_test", "Out"), "testdata/a.txt": "one"}, "-v", "-live-embeds")
	s.run("first run", nil, true, "In 1 one <nil> 1", "Out 1 one <nil> 1")
	s.run("a file", map[string]string{"testdata/a.txt": "two"}, true, "patched "+filepath.FromSlash("testdata/a.txt"), "In 1 two <nil>", "Out 1 two <nil>")
	s.run("a new file", map[string]string{"testdata/b.txt": "b"}, true, "patched "+filepath.FromSlash("testdata/b.txt"), "In 2 two <nil>", "Out 2 two <nil>")
	s.run("and a test", map[string]string{"testdata/a.txt": "three", "out_test.go": file("app_test", "Out2")}, true, "patched", "In 2 three <nil>", "Out2 2 three <nil>")
}

// TestHgoTestModules has the ways in which hgo adds its agent to a module, and
// flags of go build.
func TestHgoTestModules(t *testing.T) {
	test := func(v string) map[string]string {
		return map[string]string{"p/p_test.go": "//go:build special\n\npackage p\n\nimport (\n\t\"testing\"\n\n\t\"example.com/dep\"\n)\n\nfunc TestP(t *testing.T) {\n\tvar fs []func() int\n\tfor i := range []int{1, 2} {\n\t\tfs = append(fs, func() int { return i })\n\t}\n\tt.Log(\"" + v + "\", dep.F(), version, fs[0]())\n}\n"}
	}
	for name, goLine := range goLines {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOFLAGS", "-tags=special -trimpath -v")
			files := test("v1")
			files["go.mod"], files["dep/go.mod"], files["dep/dep.go"] = depMod(goLine, "dep", true), "module example.com/dep\n", dep("d")
			files["p/p.go"] = "package p\n\nvar version string\n"
			s := startTests(t, files, "-ldflags=-X example.com/app/p.version=1.2", "./p")
			i := "0"
			if goLine == "1.21" {
				i = "1"
			}
			s.run("first run", nil, true, "p_test.go:16: v1 d 1.2 "+i)
			s.run("a patch", test("v2"), true, "patched p.TestP", "p_test.go:16: v2 d 1.2 "+i)
		})
	}
	t.Run("workspace", func(t *testing.T) {
		lib := func(v string) map[string]string {
			return map[string]string{"lib/lib.go": "package lib\n\nfunc Name() string { return \"" + v + "\" }\n"}
		}
		files := lib("one")
		maps.Copy(files, map[string]string{
			"go.work":       "go 1.25\n\nuse (\n\t./app\n\t./lib\n)\n",
			"lib/go.mod":    "module example.com/lib\n\ngo 1.25\n",
			"app/go.mod":    "module example.com/app\n\ngo 1.25\n",
			"app/a_test.go": "package app\n\nimport (\n\t\"testing\"\n\n\t\"example.com/lib\"\n)\n\nfunc TestA(t *testing.T) { t.Log(\"lib\", lib.Name()) }\n",
		})
		s := startTests(t, files, "-v", "./app")
		s.run("first run", nil, true, "lib one")
		s.run("another module", lib("two"), true, "patched lib.Name", "lib two")
	})
}

func TestHgoTestRefused(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "a.go": "package app\n", "a_test.go": "package app\n", "b/b.go": "package b\n"})
	for _, tc := range []struct{ args, goflags, want string }{
		{"-bench=.", "", "-bench is not supported"},
		{"-fuzz=F", "", "-fuzz is not supported"},
		{"-cover", "", "-cover is not supported"},
		{"-coverprofile=c.out", "", "-coverprofile is not supported"},
		{"-cpuprofile=c.out", "", "-cpuprofile is not supported"},
		{"-race", "", "-race is not supported"},
		{"-c", "", "-c is not supported"},
		{"-list=.", "", "-list is not supported"},
		{"-vet=all", "", "-vet is not supported"},
		{"-overlay=x.json", "", "-overlay is not supported by hgo test"},
		{"-timeout=x", "", "invalid value \"x\" for flag -timeout"},
		{". ./b", "", "hgo test takes one package"},
		{"./...", "", "more than one package"},
		{"./b", "", "no test files in ./b"},
		{"fmt", "", "fmt is not in a module that you work on"},
		{"", "-bench=.", "GOFLAGS: -bench is not supported"},
		{"", "-gcflags=-m", "GOFLAGS has -gcflags=-m"},
		{"", "-short=maybe", "invalid value \"maybe\" for flag -short"},
	} {
		c := exec.Command(hgo(t), append([]string{"test", "-go", goBin()}, strings.Fields(tc.args)...)...)
		c.Dir, c.Env = dir, append(env(), "GOFLAGS="+tc.goflags)
		timeout := time.AfterFunc(time.Minute, func() { _ = c.Process.Kill() })
		out, err := c.CombinedOutput()
		timeout.Stop()
		if err == nil || !strings.Contains(filepath.ToSlash(string(out)), tc.want) {
			t.Errorf("hgo test %s (GOFLAGS=%s): %v, want %q:\n%s", tc.args, tc.goflags, err, tc.want, out)
		}
	}
}

// TestHgoTestState: what can make a result differ from that of go test is
// reported, and does not with -fresh.
func TestHgoTestState(t *testing.T) {
	prog := func(user, test string) map[string]string {
		return map[string]string{"a.go": `package app

var steps = []func(){addUser}

var users = map[string]string{}

func addUser() { users["a"] = "` + user + `" }
`, "a_test.go": `package app

import (
	"os"
	"testing"
)

var count int

func TestMain(m *testing.M) {
	for _, s := range steps {
		s()
	}
	os.Exit(m.Run())
}

func TestA(t *testing.T) {
	count++
	t.Log(count, users["a"], "` + test + `")
	if count > 2 {
		t.Error("only good twice")
	}
}
`}
	}
	const left, setup = "this run starts with what earlier ones left in app.count;", "app.addUser may have run before the tests, and what it did then stays;"
	t.Run("default", func(t *testing.T) {
		s := startTests(t, prog("u1", "v1"), "-v")
		s.run("first run", nil, true, "1 u1 v1", "!"+left, "!"+setup)
		s.run("a test", prog("u1", "v2"), true, "2 u1 v2", left, "!"+setup)
		s.run("again", prog("u1", "v3"), false, "3 u1 v3", "!"+left)
		s.run("the setup", prog("u2", "v3"), false, "4 u1 v3", setup, "patched app.addUser")
		if out := s.run("again", prog("u3", "v3"), false, "5 u1 v3"); strings.Contains(out, setup) {
			t.Error("told twice")
		}
	})
	t.Run("-fresh", func(t *testing.T) {
		s := startTests(t, prog("u1", "v1"), "-v", "-fresh")
		s.run("first run", nil, true, "1 u1 v1")
		s.run("a test", prog("u1", "v2"), true, "1 u1 v2")
		s.run("the setup", prog("u2", "v2"), true, "1 u2 v2")
		s.run("a failure", prog("u2", "v3\"); t.Fatal(\"bad"), false, "1 u2 v3")
		if code := s.stop(); code != 1 {
			t.Errorf("exit code %d", code)
		}
	})
}

// TestHgoTestValues: a new initial value is there for the next run, unless what
// runs once used the old one, or a test changed the variable.
func TestHgoTestValues(t *testing.T) {
	prog := func(limit, name, count, row string) map[string]string {
		return map[string]string{"a.go": `package app

import "sync"

var limit = ` + limit + `

var name = "` + name + `"

var count = ` + count + `

var opened string

var Kind = sync.OnceValue(func() string { return "kind " + kind })

var kind = "k1"

func Open() { opened = "db of " + name }

func Allowed(n int) bool { return n <= limit }
`, "a_test.go": `package app

import (
	"os"
	"testing"
)

var runs int

var cases = []struct {
	n    int
	want bool
}{
	{1, true},
	` + row + `
}

func TestMain(m *testing.M) {
	Open()
	os.Exit(m.Run())
}

func TestAllowed(t *testing.T) {
	runs++
	t.Log("run", runs, "with", opened, limit, Kind())
	for _, c := range cases {
		if got := Allowed(c.n); got != c.want {
			t.Errorf("Allowed(%d) = %v", c.n, got)
		}
	}
}

func TestCount(t *testing.T) {
	if count++; count > 50 {
		count = 0
	}
}
`}
	}
	const left = "this run starts with what earlier ones left in "
	s := startTests(t, prog("10", "a", "0", "{20, false},"), "-v")
	s.run("first run", nil, true, "run 1 with db of a 10")
	s.run("a value", prog("20", "a", "0", "{20, false},"), false, "patched app.limit ·", "run 2 with db of a 20", "Allowed(20) = true", left+"app.count, app.runs;", "!restarting")
	s.run("a row of a table", prog("20", "a", "0", "{20, true}, {21, false},"), true, "patched app.cases ·", "run 3 with db of a 20", "!"+left, "!restarting")
	s.run("used by TestMain", prog("20", "b", "0", "{20, true}, {21, false},"), true, "which runs only once, may have used the old one: app.name", "run 1 with db of b 20")
	files := prog("20", "b", "5", "{20, true}, {21, false},")
	s.run("changed by a test", files, true, "restarting", "app.count", "run 1 with db of b 20 kind k1")
	files["a.go"] = strings.Replace(files["a.go"], "k1", "k2", 1)
	s.run("used in sync.OnceValue", files, true, "the initialization of variables in app may have used the old one: app.kind", "run 1 with db of b 20 kind k2")
}

// TestHgoTestFresh: with -fresh all that go test does works.
func TestHgoTestFresh(t *testing.T) {
	file := func(pkg, test, embedded string) map[string]string {
		return map[string]string{pkg + "/a_test.go": "package " + pkg + "\n\nimport (\n\t_ \"embed\"\n\t\"testing\"\n)\n\n//go:embed a.txt\nvar a string\n\nfunc TestA(t *testing.T) { " + test + " }\n",
			pkg + "/a.txt": embedded}
	}
	t.Setenv("GOFLAGS", "-tags=x -count=1")
	files := file("a", `t.Log("a1", a)`, "one")
	maps.Copy(files, file("b", `t.Log("b1", a)`, "one"))
	s := startTests(t, files, "-fresh", "-v", "-cover", "./...", "-run=A")
	s.until("^ok  \t")
	s.run("first run", nil, true, "b1 one", "coverage:")
	save := func(files map[string]string, pass bool, wants ...string) {
		t.Helper()
		s.save(files)
		first := s.until(resultLine)
		out := first + s.until(resultLine)
		if got := !strings.Contains(out, "FAIL\t"); got != pass {
			t.Errorf("passed: %v\n%s", got, out)
		}
		for _, w := range wants {
			if !strings.Contains(out, w) {
				t.Errorf("want %q:\n%s", w, out)
			}
		}
	}
	save(file("a", `t.Log("a2", a)`, "one"), true, "a2 one", "b1 one")
	save(map[string]string{"b/a.txt": "two"}, true, "a2 one", "b1 two")
	save(file("a", `t.Lgo("a2", a)`, "one"), false, "t.Lgo undefined", "FAIL\texample.com/app/a [build failed]")
	s.until("^FAIL$")
	// go test shows the output of one of several packages when it is done, so
	// this tells in another way that it hangs.
	hangs := filepath.Join(t.TempDir(), "hangs")
	stuck := file("a", "_ = os.WriteFile(`"+hangs+"`, nil, 0o600); select {}", "one")
	stuck["a/a_test.go"] = strings.Replace(stuck["a/a_test.go"], "\"testing\"", "\"os\"\n\t\"testing\"", 1)
	s.save(stuck)
	for end := time.Now().Add(time.Minute); ; time.Sleep(50 * time.Millisecond) {
		if _, err := os.Stat(hangs); err == nil {
			break
		} else if time.Now().After(end) {
			t.Fatal("the tests did not start again")
		}
	}
	t0 := time.Now()
	save(file("a", `t.Log("a3", a)`, "one"), true, "a3 one", "ending the tests")
	if time.Since(t0) > time.Minute {
		t.Error("too slow")
	}
	s.until("waiting for the next save") // go test has ended too
	if code := s.stop(); code != 0 {
		t.Errorf("exit code %d", code)
	}
	if s = startTests(t, files, "-fresh", "-nonsense"); true {
		<-s.done
		if code := s.stop(); code != 2 {
			t.Errorf("exit code %d for a wrong flag", code)
		}
	}
}

// TestHgoTestStuck: a save ends a run that does not end by itself, and hgo
// restart starts the tests again.
func TestHgoTestStuck(t *testing.T) {
	file := func(body string) map[string]string {
		return map[string]string{"a_test.go": "package app\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {\n\t" + body + "\n}\n"}
	}
	s := startTests(t, file(`println("in"); select {}`), "-v")
	s.until("^in$")
	s.run("fixed", file(`t.Log("out")`), true, "ending the tests", "building", "a_test.go:6: out")
	c := exec.Command(hgo(t), "restart", s.dir)
	c.Env = env()
	if out, err := c.CombinedOutput(); err != nil {
		t.Errorf("hgo restart: %v\n%s", err, out)
	}
	s.run("hgo restart", nil, true, "asked for with hgo restart", "a_test.go:6: out")
	s.run("a patch", file(`t.Log("out", 2)`), true, "patched app.TestA", "a_test.go:6: out 2")
}

// TestHgoTestOnPatch: functions registered with reload.OnPatch are done before
// the tests run.
func TestHgoTestOnPatch(t *testing.T) {
	file := func(v string) map[string]string {
		return map[string]string{"a.go": "package app\n\nfunc Version() string { return \"" + v + "\" }\n",
			"go.mod": "module example.com/app\n\ngo 1.25\n\nrequire github.com/hamdiwanis/hotgraft v0.0.0\n\nreplace github.com/hamdiwanis/hotgraft => " + filepath.ToSlash(root) + "\n",
			"a_test.go": `package app

import (
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/reload"
)

// As a value: a direct call in TestMain would restart.
var version = Version

var made string

func TestMain(m *testing.M) {
	remake := func(reload.Patch) { time.Sleep(200 * time.Millisecond); made = version() }
	remake(reload.Patch{})
	reload.OnPatch(remake)
	m.Run()
}

func TestA(t *testing.T) { t.Log(made, Version()) }
`}
	}
	s := startTests(t, file("v1"), "-v")
	s.run("first run", nil, true, "v1 v1")
	s.run("a patch", file("v2"), true, "patched app.Version", "v2 v2")
}
