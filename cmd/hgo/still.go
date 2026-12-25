package main

import (
	"slices"
	"time"

	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A patch is for the next call of a function. If a goroutine is in the middle
// of one that does not return, a loop in main for example, there is no next
// call: hgo says "patched", and nothing happens. So it looks a moment later
// whether that is so.

// stillAfter is that moment. Handlers of requests are usually done by then.
var stillAfter = 2 * time.Second

// stillLook is such a look, after the last patch.
type stillLook struct {
	timer *time.Timer
	found chan []string
}

// lookLater makes hgo look which of the functions funcs, just patched, run on
// with their old code.
func (r *runner) lookLater(funcs []string) {
	pid, req := r.app.cmd.Process.Pid, proto.Request{Still: funcs, Instance: r.app.instance}
	found := make(chan []string, 1)
	r.still = &stillLook{found: found, timer: time.AfterFunc(stillAfter, func() {
		if debugged(pid) {
			return // it may have been stopped all the time
		}
		if resp, err := ask(pid, req, 10*time.Second, nil, nil); err == nil && resp.OK {
			found <- resp.Still
		}
	})}
}

// looked returns a channel for what the look finds.
func (r *runner) looked() <-chan []string {
	if r.still == nil {
		return nil
	}
	return r.still.found
}

// forgetLook drops the look: there is another save, or program.
func (r *runner) forgetLook() {
	if r.still != nil {
		r.still.timer.Stop()
		r.still = nil
	}
}

// stillOld says that the functions funcs run on with their old code. That can be
// a loop or just a slow one, so it is no mistake.
func stillOld(funcs []string) {
	if len(funcs) == 0 {
		return
	}
	run, it := "still runs its", "it"
	if len(funcs) > 1 {
		run, it = "still run their", "one"
	}
	line("!", cYellow, names(funcs)+" "+run+" old code; the new one is used the next time "+it+" is called")
	if slices.Contains(funcs, "main.main") {
		detail("main.main is only called when the program starts: hgo restart starts it again")
	}
	emit("still_running", stillRunningEvent{fullNames(funcs)})
}
