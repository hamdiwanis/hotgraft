//go:build e2e

package e2e

import (
	"fmt"
	"go/version"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// checkout returns a clean clone of repo at commit, in $HOTGRAFT_E2E_DIR (or
// the user cache directory), cloning it the first time.
func checkout(t *testing.T, repo, commit string) string {
	t.Helper()
	base := os.Getenv("HOTGRAFT_E2E_DIR")
	if base == "" {
		c, err := os.UserCacheDir()
		if err != nil {
			t.Fatal(err)
		}
		base = filepath.Join(c, "hotgraft", "e2e")
	}
	dir := filepath.Join(base, filepath.Base(repo)+"-"+commit[:12])
	git := func(args ...string) string {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		git("init", "-q")
		// Retry the network step: CI runners lose connections now and then.
		var err error
		for try := range 3 {
			time.Sleep(time.Duration(try*try) * 5 * time.Second)
			c := exec.Command("git", "fetch", "-q", "--depth", "1", repo, commit)
			c.Dir = dir
			var out []byte
			if out, err = c.CombinedOutput(); err == nil {
				break
			}
			t.Logf("git fetch %s (try %d): %v\n%s", repo, try+1, err, out)
		}
		if err != nil {
			t.Fatalf("could not fetch %s", repo)
		}
		git("checkout", "-q", "FETCH_HEAD")
	}
	if st := git("status", "--porcelain"); st != "" {
		t.Fatalf("%s has local changes:\n%s", dir, st)
	}
	t.Cleanup(func() {
		if st := git("status", "--porcelain"); st != "" {
			t.Errorf("hgo or the test changed the checkout:\n%s", st)
		}
	})
	return dir
}

// needGo skips the test when the toolchain is older than the program needs.
func needGo(t *testing.T, minor int) {
	t.Helper()
	out, err := exec.Command(goBin(), "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	var major, m int
	if _, err := fmt.Sscanf(strings.TrimSpace(string(out)), "go%d.%d", &major, &m); err != nil || m < minor {
		t.Skipf("needs Go 1.%d, have %s", minor, strings.TrimSpace(string(out)))
	}
}

// needModGo skips the test when the toolchain is older than the go line in
// dir/go.mod: a project can raise it to a patch release a CI image hasn't
// caught up with yet.
func needModGo(t *testing.T, dir string) {
	t.Helper()
	mod, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^go (\S+)`).FindSubmatch(mod)
	if m == nil {
		return
	}
	out, err := exec.Command(goBin(), "env", "GOVERSION").Output()
	if err != nil {
		t.Fatal(err)
	}
	have := strings.TrimSpace(string(out))
	if want := "go" + string(m[1]); version.Compare(have, want) < 0 {
		t.Skipf("go.mod needs %s, have %s", want, have)
	}
}

// TestGoHTTPBin runs github.com/mccutchen/go-httpbin, unmodified, under hgo:
// handlers, helpers, middleware closures, generics, a subpackage and go:embed.
func TestGoHTTPBin(t *testing.T) {
	needGo(t, 26)
	dir := checkout(t, "https://github.com/mccutchen/go-httpbin", "8b1bc1433750404fefd2a419cda3720d3088701b")
	needModGo(t, dir)
	addr := freeAddr(t)
	host, port, _ := strings.Cut(addr, ":")
	s := Start(t, dir, "./cmd/go-httpbin", addr, "-host", host, "-port", port)
	s.dir = filepath.Join(dir, "httpbin") // the edits are in the library package
	r := func(file, old, new string) Replace { return Replace{file, old, new} }
	robots := func() string { return s.Body("/robots.txt") }

	RunEdits(t, s, []Edit{
		{Name: "handler: raw string literal",
			Saves: []Replace{r("handlers.go", "Disallow: /deny\n`)", "Disallow: /deny\nDisallow: /hot\n`)")},
			Want:  Patched, Check: func() bool { return strings.Contains(robots(), "Disallow: /hot") }},
		{Name: "handler: expression",
			Saves: []Replace{r("handlers.go", `UserAgent: r.Header.Get("User-Agent"),`, `UserAgent: "hot " + r.Header.Get("User-Agent"),`)},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/user-agent"), `"user-agent": "hot `) }},
		{Name: "helper function",
			Saves: []Replace{r("helpers.go", `return fmt.Sprintf("%x-%x-%x-%x-%x", buff[0:4]`, `return fmt.Sprintf("hot-%x-%x-%x-%x-%x", buff[0:4]`)},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/uuid"), `"hot-`) }},
		{Name: "middleware closure built at startup",
			Saves: []Replace{r("middleware.go", "respHeader.Set(\"Access-Control-Allow-Credentials\", \"true\")\n",
				"respHeader.Set(\"Access-Control-Allow-Credentials\", \"true\")\n\t\trespHeader.Set(\"X-Hot\", \"1\")\n")},
			Want: Patched, Check: func() bool { _, h, _ := s.Get("/get"); return h.Get("X-Hot") == "1" }},
		{Name: "generic function",
			Saves: []Replace{r("helpers.go", "\t\tif randomNumber < currentWeight {\n\t\t\treturn wc.Choice", "\t\tif randomNumber < currentWeight {\n\t\t\treturn choices[0].Choice")},
			Want:  Patched, Check: func() bool {
				for range 5 {
					if code, _, _ := s.Get("/status/200:0.01,418:0.99"); code != 200 {
						return false
					}
				}
				return true
			}},
		{Name: "function in a subpackage",
			Saves: []Replace{r("digest/digest.go", `"Digest qop=auth, realm=%#v, algorithm=%s, nonce=%s, opaque=%s"`, `"Digest qop=auth, realm=%#v, algorithm=%s, nonce=%s, opaque=%s, hot=1"`)},
			Want:  Patched, Check: func() bool {
				_, h, _ := s.Get("/digest-auth/auth/user/passwd")
				return strings.Contains(h.Get("WWW-Authenticate"), "hot=1")
			}},
		{Name: "constant used by many functions",
			Saves: []Replace{r("responses.go", `textContentType   = "text/plain; charset=utf-8"`, `textContentType   = "text/plain; charset=utf-8; hot=1"`)},
			Want:  Patched, Check: func() bool { _, h, _ := s.Get("/robots.txt"); return strings.Contains(h.Get("Content-Type"), "hot=1") }},
		{Name: "std package the program never imported",
			Saves: []Replace{
				r("handlers.go", "import (\n", "import (\n\t\"container/ring\"\n"),
				r("handlers.go", "writeResponse(w, http.StatusOK, textContentType, robotsTxt)",
					"robotsTxt = append(robotsTxt, fmt.Sprintf(\"# ring %d\\n\", ring.New(3).Len())...)\n\twriteResponse(w, http.StatusOK, textContentType, robotsTxt)")},
			Want: Patched, Check: func() bool { return strings.Contains(robots(), "# ring 3") }},
		{Name: "std package with init the program never linked",
			Saves: []Replace{
				r("handlers.go", "import (\n", "import (\n\t\"encoding/base32\"\n"),
				r("handlers.go", "writeResponse(w, http.StatusOK, textContentType, robotsTxt)",
					"robotsTxt = append(robotsTxt, base32.StdEncoding.EncodeToString([]byte(\"hi\"))...)\n\twriteResponse(w, http.StatusOK, textContentType, robotsTxt)")},
			Want: Patched, Check: func() bool { return strings.Contains(robots(), "NBUQ====") }},
		{Name: "struct field added",
			Saves: []Replace{r("responses.go", "type userAgentResponse struct {\n\tUserAgent string `json:\"user-agent\"`\n}",
				"type userAgentResponse struct {\n\tUserAgent string `json:\"user-agent\"`\n\tHot       bool   `json:\"hot\"`\n}")},
			Want: Restart, Check: func() bool { return strings.Contains(s.Body("/user-agent"), `"hot"`) }},
		{Name: "compile error",
			Saves: []Replace{r("handlers.go", `UserAgent: r.Header.Get("User-Agent"),`, "UserAgent: nope,")},
			Want:  Refused},
	})
}

// TestGlance runs github.com/glanceapp/glance, unmodified, under hgo with an
// offline config: widget methods, HTTP handlers and helpers in a 10,000-line
// package.
func TestGlance(t *testing.T) {
	needGo(t, 27)
	dir := checkout(t, "https://github.com/glanceapp/glance", "15191dab615f29371f298e1c6bcf51e8c9395e76")
	needModGo(t, dir)
	addr := freeAddr(t)
	host, port, _ := strings.Cut(addr, ":")
	cfg := filepath.Join(t.TempDir(), "glance.yml")
	if err := os.WriteFile(cfg, []byte(`server:
  host: `+host+`
  port: `+port+`
pages:
  - name: Home
    columns:
      - size: full
        widgets:
          - type: clock
          - type: calendar
          - type: html
            source: <p>static html</p>
`), 0o644); err != nil {
		t.Fatal(err)
	}
	s := Start(t, dir, ".", addr, "--config", cfg)
	s.dir = filepath.Join(dir, "internal", "glance")
	r := func(file, old, new string) Replace { return Replace{file, old, new} }

	RunEdits(t, s, []Edit{
		{Name: "widget Render method",
			Saves: []Replace{r("widget-html.go", "return widget.Source\n", "return widget.Source + \"<p>hot widget</p>\"\n")},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/api/pages/home/content/"), "hot widget") }},
		{Name: "HTTP handler",
			Saves: []Replace{r("glance.go", `w.Write([]byte("Page not found"))`, `w.Write([]byte("Page not found (hot)"))`)},
			Want:  Patched, Check: func() bool { return strings.Contains(s.Body("/nope"), "(hot)") }},
		{Name: "helper",
			Saves: []Replace{r("utils.go", "\ts = strings.ToLower(s)\n", "\ts = strings.ToLower(s) + \"-hot\"\n")},
			Want:  Patched},
		{Name: "compile error",
			Saves: []Replace{r("glance.go", `w.Write([]byte("Page not found"))`, "w.Write(nope)")},
			Want:  Refused},
	})
}
