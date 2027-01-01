package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/build"
)

// hgo run -json writes one JSON object per line for each thing that happens,
// for editors and scripts. They go to standard output, and nothing else does:
// the program's standard output goes to standard error instead, with hgo's
// messages. On a stream that the program can write to, no format would be
// safe. It may print half a line, or something that looks like an event. A
// file descriptor of their own would be, but not every editor can open one
// for a command, and on Windows few can.
//
// docs/guide/cli.md describes the events. Adding an event or a field keeps
// eventVersion; changing what one means or removing it does not.

const eventVersion = 1

// events is where the events go; nil without -json.
var events *eventLog

type eventLog struct {
	w    io.Writer
	gone func() // called once, when an event can't be written: nobody reads them any more
	dead bool
}

type (
	buildingEvent struct {
		Package string `json:"package"`
		Dir     string `json:"dir"`
	}
	watchingEvent struct {
		Package  string `json:"package"`
		Dir      string `json:"dir"`
		PID      int    `json:"pid"`
		Packages int    `json:"packages"`
	}
	patchedEvent struct {
		Functions  []string `json:"functions"`
		Variables  []string `json:"variables"`
		Files      []string `json:"files"`
		DurationMS float64  `json:"duration_ms"`
		Kept       []string `json:"kept_closures"`
		Startup    []string `json:"startup_only"`
	}
	stillRunningEvent struct {
		Functions []string `json:"functions"`
	}
	restartingEvent struct {
		Reasons []string `json:"reasons"`
	}
	compileErrorEvent struct {
		Errors  []sourceError `json:"errors"`
		Message string        `json:"message"`
	}
	sourceError struct {
		File    string `json:"file"`
		Line    int    `json:"line"`
		Column  int    `json:"column"`
		Message string `json:"message"`
	}
	refusedEvent struct {
		Functions []string `json:"functions"`
		Message   string   `json:"message"`
	}
	// messageEvent is a warning or an error.
	messageEvent struct {
		Message string `json:"message"`
	}
	crashedEvent struct {
		Signal  string `json:"signal,omitempty"` // SIGSEGV, if it was one
		Message string `json:"message"`
	}
	exitedEvent struct {
		Code int `json:"code"`
	}
	noDetails struct{}
)

// emit writes an event. what is a struct with its details.
func emit(event string, what any) {
	if events == nil || events.dead {
		return
	}
	var buf bytes.Buffer
	fmt.Fprintf(&buf, `{"version":%d,"time":%q,"event":%q,`, eventVersion, time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), event)
	head := buf.Len()
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // symbol names have < and >
	if err := enc.Encode(what); err != nil {
		panic(err) // the types above can all be encoded
	}
	b := buf.Bytes()
	if string(b[head:]) == "{}\n" {
		b = append(b[:head-1], "}\n"...)
	} else {
		b = append(b[:head], b[head+1:]...) // without its opening brace
	}
	if _, err := events.w.Write(b); err != nil {
		events.dead = true
		events.gone()
	}
}

// buildError is a go build that failed.
type buildError struct {
	err    error
	output string // what it printed, kept only with -json
	dir    string // where it ran
}

func (e *buildError) Error() string { return "build failed: " + e.err.Error() }
func (e *buildError) Unwrap() error { return e.err }

// emitError writes the event for an error that failed reports.
func emitError(err error) {
	msg, found := strings.TrimSpace(err.Error()), build.Diagnostics(err)
	var ce *build.CompileError
	var be *buildError
	var bp *breakpointError
	switch {
	case errors.As(err, &bp):
		emit("refused", refusedEvent{fullNames(bp.funcs), msg})
		return
	case errors.As(err, &ce):
		msg = strings.TrimSpace(ce.Msg)
	case errors.As(err, &be):
		found = build.ParseDiagnostics(be.output, be.dir)
		if out := strings.TrimSpace(be.output); out != "" {
			msg += "\n" + out
		}
	}
	if len(found) == 0 {
		emit("error", messageEvent{msg})
		return
	}
	var list []sourceError
	for _, d := range found {
		list = append(list, sourceError(d))
	}
	emit("compile_error", compileErrorEvent{list, msg})
}

// fullNames returns symbols by the names used outside hgo: sorted, once each,
// and without the escapes of a package path (lib%2ev1.Hello).
func fullNames(syms []string) []string {
	out := []string{}
	for _, s := range sortedOnce(syms) {
		out = append(out, strings.ReplaceAll(s, "%2e", "."))
	}
	return out
}
