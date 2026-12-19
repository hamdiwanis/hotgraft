//go:build e2e

package e2e

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// envInt reads an integer setting from the environment.
func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

// buildCounter builds examples/counter the way hgo builds programs.
func buildCounter(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "counter"+exe)
	if err := run(root, goBin(), "build", "-gcflags=all=-l", "-ldflags=-checklinkname=0", "-o", bin, "./examples/counter"); err != nil {
		t.Fatal(err)
	}
	return bin
}

// TestSoak flips the Render -> RenderV2 trampoline $HOTGRAFT_FLIPS times
// (default 20000) while 8 goroutines call Render and the GC runs in a loop.
func TestSoak(t *testing.T) {
	bin := buildCounter(t)
	flips := envInt("HOTGRAFT_FLIPS", 20000)
	c := exec.Command(bin, "-flip", strconv.Itoa(flips), "-interval", "1ms", "-workers", "8", "-gc", "-quiet")
	c.Env = append(env(), "GOGC=10", "HOTGRAFT=off")
	out, err := c.CombinedOutput()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if err != nil {
		t.Fatalf("counter: %v\n%s", err, crashExcerpt(string(out)))
	}
	last := lines[len(lines)-1]
	t.Log(last)
	// Both bodies must have run, or the flips tested nothing.
	m := regexp.MustCompile(`original=(\d+) patched=(\d+)`).FindStringSubmatch(last)
	if m == nil {
		t.Fatalf("no summary line: %q", last)
	}
	if m[1] == "0" || m[2] == "0" {
		t.Errorf("one body never ran: %s", m[0])
	}
}

// TestGraft runs the counter with goroutines calling Render in a tight loop
// and the GC under pressure, and patches Render $HOTGRAFT_ROUNDS times
// (default 40) with `hgo patch`, rotating four bodies that write a global,
// add a closure, allocate, and range over a map. $HOTGRAFT_DURATION (seconds)
// patches for that long instead, as a soak.
func TestGraft(t *testing.T) {
	bin := buildCounter(t)
	hg := hgo(t)
	src := filepath.Join(root, "examples", "counter", "main.go")
	restoreSources(t, filepath.Dir(src))
	orig, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}

	var log syncBuffer
	app := exec.Command(bin, "-interval", "20ms", "-workers", strconv.Itoa(envInt("HOTGRAFT_WORKERS", 8)), "-gc="+strconv.FormatBool(envInt("HOTGRAFT_GC", 1) != 0), "-quiet")
	newGroup(app)
	app.Env = append(env(), "GOGC=10")
	app.Stdout, app.Stderr = &log, &log
	if err := app.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan error, 1)
	go func() { exited <- app.Wait() }()
	defer func() {
		if app.ProcessState == nil {
			_ = app.Process.Kill()
		}
	}()
	time.Sleep(500 * time.Millisecond)

	bodies := []func(int) string{
		func(i int) string {
			return fmt.Sprintf(`renders.Add(1); return fmt.Sprintf("vA%d tick=%%d renders=%%d mood=%%s", s.Ticks, renders.Load(), mood(s.Ticks))`, i)
		},
		func(i int) string {
			return fmt.Sprintf(`double := func(n int) int { return n * 2 + %d }; return fmt.Sprintf("vB%d double=%%d", double(s.Ticks))`, i, i)
		},
		func(i int) string {
			return fmt.Sprintf(`parts := make([]string, 0, 16); for i := 0; i < 16; i++ { parts = append(parts, fmt.Sprintf("%%d", i*%d)) }; return "vC%d " + strings.Join(parts, ",")`, i, i)
		},
		func(i int) string {
			return fmt.Sprintf(`m := map[string]int{"a": s.Ticks}; for k, v := range s.Seen { m[k] = v }; return fmt.Sprintf("vD%d keys=%%d", len(m))`, i)
		},
	}
	// \r?: Windows checkouts may have CRLF line endings.
	marker := regexp.MustCompile(`(?s)(// hotgraft:body\r?\n).*?(\r?\n\t// hotgraft:end)`)
	rounds := envInt("HOTGRAFT_ROUNDS", 40)
	end := time.Now().Add(time.Duration(envInt("HOTGRAFT_DURATION", 0)) * time.Second)
	soak := envInt("HOTGRAFT_DURATION", 0) > 0

	i := 1
	for ; soak && time.Now().Before(end) || !soak && i <= rounds; i++ {
		body := bodies[i%4](i)
		next := marker.ReplaceAllStringFunc(string(orig), func(m string) string {
			sub := marker.FindStringSubmatch(m)
			return sub[1] + "\t" + body + sub[2]
		})
		if next == string(orig) {
			t.Fatalf("round %d: the hotgraft:body markers in %s were not found", i, src)
		}
		writeAtomic(t, src, next)
		p := exec.Command(hg, "patch", "-v", "-pid", strconv.Itoa(app.Process.Pid), "-funcs", "main.Render", "-go", goBin(), "./examples/counter")
		p.Dir, p.Env = root, env()
		out, err := p.CombinedOutput()
		if err != nil {
			time.Sleep(200 * time.Millisecond) // let a crash report reach log
			t.Fatalf("round %d: hgo patch: %v\n%s\ncounter:\n%s", i, err, out, crashExcerpt(log.String()))
		}
		if !soak || i%100 == 0 {
			t.Logf("round %d: %s", i, verdict(string(out)))
		}
		time.Sleep(time.Duration(envInt("HOTGRAFT_PAUSE_MS", 300)) * time.Millisecond)
		// The counter prints a line whenever Render's first word changes:
		// this round's body ("vA7 ...") must be running.
		key := fmt.Sprintf("\nv%c%d ", "ABCD"[i%4], i)
		for deadline := time.Now().Add(5 * time.Second); !strings.Contains(log.String(), key) && time.Now().Before(deadline); {
			time.Sleep(20 * time.Millisecond)
		}
		if !strings.Contains(log.String(), key) {
			// Stop the counter so its summary says whether it still ticks
			// and which bodies ran.
			if err := interrupt(app.Process); err == nil {
				select {
				case <-exited:
				case <-time.After(5 * time.Second):
					dumpGoroutines(app.Process)
				}
			}
			t.Fatalf("round %d: the new body never ran (no %q in the output)\nhgo patch:\n%s\ncounter:\n%s", i, strings.TrimSpace(key), out, crashExcerpt(log.String()))
		}
		select {
		case err := <-exited:
			t.Fatalf("counter died after round %d: %v\n%s", i, err, crashExcerpt(log.String()))
		default:
		}
	}
	t.Logf("rounds: %d", i-1)

	if err := interrupt(app.Process); err != nil {
		_ = app.Process.Kill()
	}
	select {
	case err := <-exited:
		if err != nil {
			t.Fatalf("counter exited with %v\n%s", err, crashExcerpt(log.String()))
		}
	case <-time.After(10 * time.Second):
		dumpGoroutines(app.Process)
		<-exited
		t.Fatalf("counter did not exit within 10s of SIGINT; goroutines:\n%s", tail(log.String(), 80))
	}
}

// verdict returns hgo's ✓ or ✗ line from out, or its last line.
func verdict(s string) string {
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "✓") || strings.Contains(l, "✗") {
			return strings.TrimSpace(l)
		}
	}
	return lastLine(s)
}

func lastLine(s string) string {
	l := strings.Split(strings.TrimSpace(s), "\n")
	return l[len(l)-1]
}

func tail(s string, n int) string {
	l := strings.Split(s, "\n")
	if len(l) > n {
		l = l[len(l)-n:]
	}
	return strings.Join(l, "\n")
}

// crashExcerpt returns the start of a Go crash report in out, or its tail.
func crashExcerpt(out string) string {
	if i := regexp.MustCompile(`(?m)^(fatal|panic|runtime: |unexpected)`).FindStringIndex(out); i != nil {
		end := min(len(out), i[0]+4000)
		return out[i[0]:end]
	}
	return tail(out, 40)
}

// syncBuffer is a bytes.Buffer a process writes to while the test reads it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}
