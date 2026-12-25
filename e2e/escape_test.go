//go:build e2e

package e2e

import (
	"strings"
	"testing"
)

// TestEscape edits functions that get the address of a variable on their
// caller's stack, and may keep it after the edit. If a caller's old code went on
// running, it would leave pointers to its stack behind. The page says how many of
// the values kept so far are wrong.
func TestEscape(t *testing.T) {
	const (
		imports = "\t\"runtime\"\n\t\"sync\"\n\t\"time\"\n"
		decls   = `
type T struct {
	n, seven int
	pad      [6]int
}

var (
	mu   sync.Mutex
	kept []*T
)

func check(version string) string {
	time.Sleep(20 * time.Millisecond)
	runtime.GC()
	mu.Lock()
	defer mu.Unlock()
	wrong, last := 0, 0
	for _, p := range kept {
		if p.seven != 7*p.n || p.n <= last {
			wrong++
		}
		last = p.n
	}
	return fmt.Sprint(version, " ", len(kept) > 0, " ", wrong)
}
`
		loop = `
func loop() {
	for i := 1; ; i++ {
		x := T{n: i, seven: 7 * i}
		handle(&x)
		time.Sleep(time.Millisecond)
	}
}

func init() { go loop() }
`
		none = "\nfunc handle(p *T) { mu.Lock(); defer mu.Unlock() }\n"
		cp   = "\nfunc handle(p *T) { mu.Lock(); defer mu.Unlock(); q := *p; kept = append(kept, &q) }\n"
		keep = "\nfunc handle(p *T) { mu.Lock(); defer mu.Unlock(); kept = append(kept, p) }\n"
	)
	main := func(version, code string) map[string]string {
		return map[string]string{"main.go": serve(imports, `check("`+version+`")`, decls+code)}
	}
	t.Run("loop", func(t *testing.T) {
		s := startOne(t, main("v1", loop+none))
		step(t, s, "keeps a copy", main("v2", loop+cp), Patched, "v2 true 0")
		step(t, s, "keeps it", main("v3", loop+keep), Restart, "v3 true 0")
		const why = "main.handle now keeps p, which can be on the stack of main.loop, which is still running"
		if !strings.Contains(s.Log(), why) {
			t.Errorf("hgo did not say %q:\n%s", why, s.Log())
		}
		step(t, s, "no longer keeps it", main("v4", loop+cp), Patched, "v4 true 0")
	})
	// The caller is running most of the time, but not always.
	t.Run("caller that returns", func(t *testing.T) {
		const short = `
func pass(i int) {
	x := T{n: i, seven: 7 * i}
	time.Sleep(5 * time.Millisecond)
	handle(&x)
}

func init() {
	go func() {
		for i := 1; ; i++ {
			pass(i)
			time.Sleep(time.Millisecond)
		}
	}()
}
`
		s := startOne(t, main("v1", short+none))
		step(t, s, "keeps it", main("v2", short+keep), Patched, "v2 true 0")
		step(t, s, "keeps a copy", main("v3", short+cp), Patched, "v3 true 0")
		step(t, s, "keeps it again", main("v4", short+keep), Patched, "v4 true 0")
	})
	// The loop goes on in its first version, which nothing in the source shows
	// any more.
	t.Run("earlier version", func(t *testing.T) {
		s := startOne(t, main("v1", loop+none))
		other := strings.Replace(loop, "handle(&x)", "_ = x", 1)
		step(t, s, "not called any more", main("v2", other+none), Patched, "v2 false 0")
		step(t, s, "keeps it", main("v3", other+keep), Restart, "v3 false 0")
	})
}

// TestEscapePackages does the same to a method of another package, which main
// calls through a third one: a function of that passes the address on, or main
// calls the method itself, without importing its package. main is patched too.
// Its init calls the method as well, and need not run again.
func TestEscapePackages(t *testing.T) {
	lib := func(body string) map[string]string {
		return map[string]string{"lib/lib.go": "package lib\n\ntype T struct{ N, Seven int }\n\ntype Store struct{ Kept []*T }\n\nfunc (s *Store) Add(p *T) { " + body + " }\n"}
	}
	for _, call := range []string{"mid.Add", "mid.Jobs.Add"} {
		t.Run(call, func(t *testing.T) {
			files := lib("")
			files["mid/mid.go"] = "package mid\n\nimport \"example.com/app/lib\"\n\ntype T = lib.T\n\nvar Jobs lib.Store\n\nfunc Add(p *T) { Jobs.Add(p) }\n"
			files["main.go"] = serve("\t\"runtime\"\n\n\t\"example.com/app/mid\"", "request()", `
func init() { `+call+`(&mid.T{}) }

func request() (wrong int) {
	x := mid.T{N: len(mid.Jobs.Kept) + 1}
	x.Seven = 7 * x.N
	`+call+`(&x)
	runtime.GC()
	for i, p := range mid.Jobs.Kept {
		if p.N != i+1 || p.Seven != 7*p.N {
			wrong++
		}
	}
	return wrong
}
`)
			s := startOne(t, files)
			step(t, s, "keeps a copy", lib("q := *p; s.Kept = append(s.Kept, &q)"), Patched, "0")
			step(t, s, "keeps it", lib("s.Kept = append(s.Kept, p)"), Patched, "0")
			for range 5 {
				if got := s.Body("/"); got != "0\n" {
					t.Fatalf("the page is %q", got)
				}
			}
		})
	}
}

// TestStringBytes makes a function write to a []byte that its caller made of a
// constant string, which is in memory that can't be written.
func TestStringBytes(t *testing.T) {
	lib := func(body string) map[string]string {
		return map[string]string{"lib/lib.go": "package lib\n\nfunc First(b []byte) byte { " + body + "return b[0] }\n"}
	}
	files := lib("")
	files["main.go"] = serve("\n\t\"example.com/app/lib\"", "lib.First([]byte(text)), text", "const text = \"text\"\n")
	s := startOne(t, files)
	step(t, s, "writes to it", lib("b[0]++; "), Patched, "117 text")
}
