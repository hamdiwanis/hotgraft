package main

import (
	"bytes"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// hgo asks once, a moment after the patch, and not at all if there is another
// save before.
func TestLookLater(t *testing.T) {
	asked := make(chan proto.Request, 10)
	pid := answerAs(t, func(req proto.Request) proto.Response {
		asked <- req
		return proto.Response{OK: true, Still: req.Still[:1]}
	})
	self, err := os.FindProcess(pid)
	if err != nil {
		t.Fatal(err)
	}
	r := &runner{app: &process{cmd: &exec.Cmd{Process: self}, instance: "x"}}
	if r.looked() != nil {
		t.Error("a look before the first patch")
	}

	short(t, &stillAfter, 50*time.Millisecond)
	t0 := time.Now()
	r.lookLater([]string{"main.loop", "main.main"})
	if old := <-r.looked(); !slices.Equal(old, []string{"main.loop"}) || time.Since(t0) < stillAfter {
		t.Errorf("after %v: %q", time.Since(t0), old)
	}
	if req := <-asked; !slices.Equal(req.Still, []string{"main.loop", "main.main"}) || req.Instance != "x" {
		t.Errorf("asked for %+v", req)
	}
	r.lookLater([]string{"main.loop"})
	r.forgetLook()
	if r.looked() != nil {
		t.Error("a look after another save")
	}
	time.Sleep(4 * stillAfter)
	if len(asked) > 0 {
		t.Errorf("asked in spite of another save: %+v", <-asked)
	}
}

func TestStillOld(t *testing.T) {
	var written bytes.Buffer
	events = &eventLog{w: &written}
	defer func() { events = nil }()
	for _, tc := range []struct {
		funcs       []string
		want, event string
	}{
		{nil, "", ""},
		{[]string{"example.com/a%2eb/lib.(*Hub).run"}, "hgo ! lib.(*Hub).run still runs its old code; the new one is used the next time it is called\n",
			`"event":"still_running","functions":["example.com/a.b/lib.(*Hub).run"]}`},
		{[]string{"main.loop", "main.main"}, "hgo ! main.loop, main.main still run their old code; the new one is used the next time one is called\n" +
			"      main.main is only called when the program starts: hgo restart starts it again\n", `"functions":["main.loop","main.main"]}`},
	} {
		written.Reset()
		if out := stderr(t, func() { stillOld(tc.funcs) }); out != tc.want {
			t.Errorf("%q: printed %q, want %q", tc.funcs, out, tc.want)
		}
		if got := written.String(); !strings.HasSuffix(strings.TrimSpace(got), tc.event) || (got == "") != (tc.event == "") {
			t.Errorf("%q: event %s, want %s", tc.funcs, got, tc.event)
		}
	}
}
