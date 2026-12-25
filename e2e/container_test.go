//go:build e2e

package e2e

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const containerMain = `package main

import (
	"fmt"
	"net/http"
	"os"

	"example.com/app/store"
)

var visits int

func handler(w http.ResponseWriter, r *http.Request) {
	visits++
	fmt.Fprintln(w, os.Getpid(), store.Greeting()+",", visits > 1)
}

func main() {
	http.HandleFunc("/", handler)
	fmt.Println(http.ListenAndServe(":8080", nil))
}
`

// TestContainer runs what the docs say about containers: hgo and the program
// in one, and the source mounted from outside, where it is edited. The command
// is the one in the docs, with two differences: go install gets this checkout
// instead of the last release, and there is no terminal.
//
// It needs $HOTGRAFT_E2E_DOCKER, the docker command. Where there is no docker,
// testdata/docker.sh can take its place.
func TestContainer(t *testing.T) {
	recipe, image := containerRecipe(t)
	docker := os.Getenv("HOTGRAFT_E2E_DOCKER")
	if docker == "" {
		t.Skip("HOTGRAFT_E2E_DOCKER is not set")
	}

	proxy := t.TempDir()
	writeProxy(t, proxy, os.DirFS(root), "go.mod", "source.go", "agent", "cmd", "internal", "reload")
	dir := t.TempDir()
	lib := func(text string) map[string]string {
		return map[string]string{"store/store.go": "package store\n\nfunc Greeting() string { return \"" + text + "\" }\n"}
	}
	writeFiles(t, dir, map[string]string{"go.mod": "module example.com/app\n\ngo 1.25\n", "cmd/server/main.go": containerMain})
	writeFiles(t, dir, lib("hello"))
	if err := run(dir, "git", "init", "-q"); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() == 0 {
		// On most machines the source isn't root's, but the container is.
		if err := run(dir, "chown", "-R", "1000:1000", "."); err != nil {
			t.Fatal(err)
		}
	}

	// On its own, so that a slow or failed download is not taken for hgo.
	if err := run(dir, docker, "pull", "-q", image); err != nil {
		t.Fatal(err)
	}
	name := "hotgraft-" + filepath.Base(filepath.Dir(dir)) // TestContainer and a number
	recipe = strings.Replace(recipe, "docker run --rm -it ",
		`"$DOCKER" run --rm --name `+name+` -v "$PROXY":/proxy:ro -e GOPROXY=file:///proxy -e GOSUMDB=off `, 1)
	t.Log(recipe)
	cmd := exec.Command("sh", "-c", recipe)
	cmd.Env = append(env(), "DOCKER="+docker, "PROXY="+proxy)
	s := startCmd(t, cmd, dir, ".", "127.0.0.1:8080", func(*os.Process) error {
		return run(dir, docker, "rm", "-f", name)
	})

	pid, _, _ := strings.Cut(s.Body("/"), " ")
	step(t, s, "another package", lib("hi"), Patched, pid+" hi, true")
	step(t, s, "main", map[string]string{"cmd/server/main.go": strings.Replace(containerMain, `","`, `"!"`, 1)}, Patched, pid+" hi! true")
}

// containerRecipe returns the command of the docs and the image it uses.
func containerRecipe(t *testing.T) (recipe, image string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "docs", "guide", "projects.md"))
	if err != nil {
		t.Fatal(err)
	}
	docs := strings.ReplaceAll(string(data), "\r\n", "\n")
	_, docs, _ = strings.Cut(docs, "\n## Containers\n")
	m := regexp.MustCompile("(?s)^[^#]*?\n```sh\n(docker run --rm -it .*? (golang:\\S+) .*?)```").FindStringSubmatch(docs)
	if m == nil {
		t.Fatal(`docs/guide/projects.md has no "docker run --rm -it ... golang:VERSION ..." under Containers`)
	}
	if !strings.Contains(m[1], " ./cmd/server") || !strings.Contains(m[1], " 8080:8080 ") {
		t.Fatalf("this test has a program in ./cmd/server that listens on port 8080; the docs have\n%s", m[1])
	}
	return m[1], m[2]
}
