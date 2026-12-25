package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// failing fails after n writes.
type failing struct{ n int }

func (w *failing) Write(p []byte) (int, error) {
	if w.n--; w.n < 0 {
		return 0, errors.New("broken pipe")
	}
	return len(p), nil
}

func TestEmit(t *testing.T) {
	defer func() { events = nil }()
	emit("patched", noDetails{}) // without -json: nothing happens

	var buf bytes.Buffer
	events = &eventLog{w: &buf}
	dir := t.TempDir()
	file, _ := json.Marshal(filepath.Join(dir, "a.go"))
	exit := errors.New("exit status 1")
	for _, tc := range []struct {
		name string
		do   func()
		want string // after the time
	}{
		{"no details", func() { emit("unchanged", noDetails{}) }, `"event":"unchanged"}`},
		{"empty lists", func() { emit("patched", patchedEvent{fullNames([]string{"m.F[<-chan int]"}), 1.5, fullNames(nil)}) },
			`"event":"patched","functions":["m.F[<-chan int]"],"duration_ms":1.5,"kept_closures":[]}`},
		{"exit code 0", func() { emit("exited", exitedEvent{0}) }, `"event":"exited","code":0}`},
		{"compile error", func() {
			emitError(fmt.Errorf("x: %w", &build.CompileError{Msg: "a.go:1:2: b\n", Diagnostics: []build.Diagnostic{{File: filepath.Join(dir, "a.go"), Line: 1, Column: 2, Message: "b"}}}))
		}, `"event":"compile_error","errors":[{"file":` + string(file) + `,"line":1,"column":2,"message":"b"}],"message":"a.go:1:2: b"}`},
		{"go build", func() { emitError(&buildError{exit, "# m\n./a.go:1: b\n", dir}) },
			`"event":"compile_error","errors":[{"file":` + string(file) + `,"line":1,"column":0,"message":"b"}],"message":"build failed: exit status 1\n# m\n./a.go:1: b"}`},
		{"go build, not about the source", func() { emitError(&buildError{exit, "no space left\n", dir}) },
			`"event":"error","message":"build failed: exit status 1\nno space left"}`},
		{"breakpoint", func() {
			emitError(fmt.Errorf("%w\nclear it", &breakpointError{[]string{"app/v%2e2.F"}}))
		}, `"event":"refused","functions":["app/v.2.F"],"message":"not patched: a debugger has a breakpoint at the start of v.2.F\nclear it"}`},
		{"another error", func() { emitError(errors.New("agent: \"no\"")) }, `"event":"error","message":"agent: \"no\""}`},
	} {
		buf.Reset()
		tc.do()
		got := regexp.MustCompile(`^\{"version":1,"time":"20\d\d-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z",`).ReplaceAllString(buf.String(), "")
		if got != tc.want+"\n" {
			t.Errorf("%s:\ngot  %swant %s", tc.name, got, tc.want)
		}
		if !json.Valid(buf.Bytes()) {
			t.Errorf("%s: not JSON", tc.name)
		}
	}

	gone := 0
	events = &eventLog{w: &failing{1}, gone: func() { gone++ }}
	for i, want := range []int{0, 1, 1} {
		emit("unchanged", noDetails{})
		if gone != want {
			t.Errorf("after event %d gone was called %d times, want %d", i, gone, want)
		}
	}
}
