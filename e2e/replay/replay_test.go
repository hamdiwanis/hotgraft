//go:build unix

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestShort(t *testing.T) {
	for reason, want := range map[string]string{
		"signature changed: store.Name":                                            "signature changed",
		"type changed: store.User, and 12 values are in use, one is a value of it": "type changed: ..., and N values are in use, one is a value of it",
		"and 3 more embedded files":                                                "and N more embedded files",
	} {
		if got := short(reason); got != want {
			t.Errorf("short(%q) = %q, want %q", reason, got, want)
		}
	}
}

func TestResults(t *testing.T) {
	r := results{}
	var ends []int
	for i, l := range []string{
		`{"Action":"start","Package":"p"}`,
		`go: downloading something`,
		`{"Action":"pass","Package":"p","Test":"A"}`,
		`{"Action":"fail","Package":"p","Test":"B"}`,
		`{"Action":"pass","Package":"p","Test":"B"}`, // the second round
		`{"Action":"output","Package":"p","Test":"C","Output":"x"}`,
		`{"Action":"fail","Package":"p"}`,
	} {
		if r.add(l) {
			ends = append(ends, i)
		}
	}
	if want := (results{"A": {"pass"}, "B": {"fail", "pass"}, "": {"fail"}}); !reflect.DeepEqual(r, want) || !slices.Equal(ends, []int{6}) {
		t.Errorf("%v, ends at %v; want %v at 6", r, ends, want)
	}
	for _, tc := range []struct {
		a, b results
		want []string
	}{
		{results{"A": {"pass"}, "": {"pass"}}, results{"A": {"pass"}, "": {"pass"}}, nil},
		{results{"A": {"pass"}, "": {"pass"}}, results{"A": {"fail"}, "B": {"pass"}, "": {"fail"}}, []string{"A", "B"}},
		{results{"A": {"pass"}, "": {"fail"}}, results{"A": {"pass"}, "": {"pass"}}, []string{""}}, // it crashed after the tests
	} {
		if got := differences(tc.a, tc.b); !slices.Equal(got, tc.want) {
			t.Errorf("differences(%v, %v) = %q, want %q", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestExcused(t *testing.T) {
	pass, fail := []string{"pass"}, []string{"fail"}
	want := results{"A": pass, "A/x": pass, "A/y": pass, "B": pass, "B/x": pass, "C": pass, "C/0xc1": pass, "": pass}
	// A fails in a second round, and crashes the process: C doesn't run again.
	twice := results{"A": {"pass", "fail"}, "A/x": {"pass", "pass"}, "A/y": {"pass", "fail"}, "B": {"pass", "pass"}, "B/x": {"pass", "pass"}, "C": pass, "C/0xc2": pass, "": fail}
	unpatched := results{"A": pass, "A/x": pass, "A/y": pass, "B": pass, "B/x": pass, "C": pass, "C/0xc3": pass, "": pass}
	for _, tc := range []struct {
		test string
		got  results
		want bool
	}{
		{"A", results{"A": fail}, true},
		{"A", results{}, false},
		{"A/x", results{"A": fail, "A/x": fail}, true},
		{"A/x", results{"A": pass}, false},
		{"B", results{"B": fail}, false},
		{"B", results{}, false},
		{"B/x", results{"B": pass}, false},
		{"B/old", results{"B/old": pass}, false},
		{"C", results{}, true},
		{"C", results{"C": fail}, false},
		{"C/0xc1", results{"C": pass, "C/0xc4": pass}, true},
		{"C/0xc4", results{"C": pass, "C/0xc4": pass}, true},
		{"C/0xc4", results{"C": fail, "C/0xc4": fail}, false},
		{"", results{"": fail}, true},
		{"", results{"": pass}, true},
	} {
		if got := excused(tc.test, tc.got, want, twice, unpatched); got != tc.want {
			t.Errorf("excused(%q, %v) = %v", tc.test, tc.got, got)
		}
	}
}

func TestDifference(t *testing.T) {
	got := difference("200 text/plain\nsame\nold answer", "200 text/plain\nsame\nnew answer")
	if want := "patched: old answer\nnew:     new answer"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
	if got := difference("a\nb", "a"); got != "patched: b\nnew:     (nothing)" {
		t.Errorf("%q", got)
	}
}

func TestEqual(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{`["a","b c"]`, `["b c","a"]`, true},
		{`["a",1]`, `["a",2]`, false},
		{`["a"]`, `["a","a"]`, false},
	} {
		if got := equal(tc.a, tc.b); got != tc.want {
			t.Errorf("equal(%s, %s) = %v", tc.a, tc.b, got)
		}
	}
}

// TestSteps makes a repository and looks which of its commits count.
func TestSteps(t *testing.T) {
	origin := t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", append([]string{"-c", "user.name=a", "-c", "user.email=a@example.com", "-c", "commit.gpgsign=false"}, args...)...)
		c.Dir = origin
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %q: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commit := func(subject string, files map[string]string) {
		t.Helper()
		for name, text := range files {
			name = filepath.Join(origin, name)
			if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(name, []byte(text), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "-A")
		git("commit", "-q", "-m", subject)
	}
	git("init", "-q")
	mainGo := "package main\n\nimport _ \"embed\"\n\n//go:embed a.txt\nvar a string\n\nfunc main() { println(a) }\n"
	commit("first", map[string]string{"go.mod": "module example.com/p\n\ngo 1.25\n", "main.go": mainGo, "a.txt": "a"})
	commit("code", map[string]string{"main.go": mainGo + "\n// more\n"})
	commit("outside", map[string]string{"README.md": "x", "tool/tool.go": "package tool\n", "main_test.go": "package main\n"})
	commit("embed", map[string]string{"a.txt": "b"})
	commit("both", map[string]string{"a.txt": "c", "main.go": mainGo})
	commit("modules", map[string]string{"go.mod": "module example.com/p\n\ngo 1.25.0\n", "a.txt": "d"})

	w := &walk{project: project{name: "p", repo: origin, commit: git("rev-parse", "HEAD"), main: "."}, mode: "serve", dir: t.TempDir()}
	commits, err := w.commits()
	if err != nil {
		t.Fatal(err)
	}
	if len(commits) != 6 {
		t.Fatalf("%d commits, want 6", len(commits))
	}
	for _, tc := range []struct {
		n    int
		want []string
	}{
		{10, []string{": 0", "code: code 2", "embed: embed 2", "both: both 4", "modules: modules 4"}},
		{2, []string{": 0", "both: both 4", "modules: modules 4"}},
	} {
		steps, err := w.steps(commits, tc.n)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, s := range steps {
			got = append(got, strings.TrimSpace(s.subject+": "+s.kind)+" "+string(rune('0'+s.lines)))
		}
		got[0] = ": 0"
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("the last %d: %q, want %q", tc.n, got, tc.want)
		}
	}
}

// TestProjects checks what would only show after a long build.
func TestProjects(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range projects {
		if seen[p.name] || p.repo == "" || len(p.commit) != 40 || p.main == "" && p.args != nil {
			t.Errorf("%s: incomplete, or there twice", p.name)
		}
		seen[p.name] = true
		if p.args != nil && (len(p.requests) == 0 || p.requests[0].method != "") {
			t.Errorf("%s: the first request has to be a GET", p.name)
		}
		for _, r := range p.requests {
			if !strings.HasPrefix(r.path, "/") || strings.Contains(r.path, " ") {
				t.Errorf("%s: %q is no path", p.name, r.path)
			}
		}
	}
}
