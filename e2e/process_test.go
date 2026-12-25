//go:build e2e && !windows

package e2e

import (
	"testing"
)

// TestNoFiles saves while the program has no free file descriptors. The agent
// can't accept hgo's connection then, and has to once there are some again.
func TestNoFiles(t *testing.T) {
	const decls = `
func eat() string {
	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return err.Error()
	}
	lim.Cur = 64
	if err := syscall.Setrlimit(syscall.RLIMIT_NOFILE, &lim); err != nil {
		return err.Error()
	}
	var fs []*os.File
	for {
		f, err := os.Open(os.DevNull)
		if err != nil {
			break
		}
		fs = append(fs, f)
	}
	time.AfterFunc(5*time.Second, func() {
		for _, f := range fs {
			f.Close()
		}
	})
	return "eaten"
}

func init() {
	http.HandleFunc("/eat", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, eat()) })
}
`
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.25\n",
		"main.go": serve("\t\"syscall\"\n\t\"time\"", `"v1"`, decls),
	})
	addr := freeAddr(t)
	s := Start(t, dir, ".", addr, addr)
	if got := s.Body("/eat"); got != "eaten" {
		t.Fatal(got)
	}
	s.Save([]Replace{{"main.go", `"v1"`, `"v2"`}}, false)
	if v, d := s.Verdict(); v != Patched {
		t.Fatalf("%s %s, want %s", v, d, Patched)
	}
	if got := s.Body("/"); got != "v2\n" {
		t.Errorf("got %q, want v2", got)
	}
}
