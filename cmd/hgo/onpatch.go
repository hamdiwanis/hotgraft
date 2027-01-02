package main

import (
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// hook runs the command of -on-patch when a save is live. It runs one at a
// time: what is saved while it runs is told to one more run, when it is done.
// Only the main loop uses it, so that no message ends up inside another.
type hook struct {
	command string
	running *exec.Cmd // nil when it does not run
	started time.Time
	warned  bool
	done    chan error // the result of running
	next    *change    // for the next run
	groups  []int      // process groups of runs that left something in the background
}

// change is what a run of the command is about.
type change struct {
	restarted bool     // else the program was patched
	pid       int      // the program's process id
	funcs     []string // patched since the restart, if there was one
	vars      []string // set since then
	files     []string // embedded, put into the program since then
}

func newHook(command string) *hook { return &hook{command: command, done: make(chan error, 1)} }

// finishes returns a channel with the result of the command that runs.
func (h *hook) finishes() <-chan error {
	if h == nil {
		return nil
	}
	return h.done
}

// live says that a save is live. Without -on-patch, h is nil.
func (h *hook) live(c change) {
	if h == nil {
		return
	}
	if h.running == nil {
		h.start(c)
		return
	}
	if h.next != nil && !c.restarted {
		c.restarted, c.funcs = h.next.restarted, slices.Concat(h.next.funcs, c.funcs)
		c.vars, c.files = slices.Concat(h.next.vars, c.vars), slices.Concat(h.next.files, c.files)
	}
	h.next = &c
	if d := time.Since(h.started); d > 5*time.Second && !h.warned {
		h.warned = true
		warn("-on-patch: the command still runs after %s; it runs again when it is done", ms(d.Round(time.Second)))
	}
}

func (h *hook) start(c change) {
	cmd := shellCommand(h.command)
	cmd.Env = append(userEnv(cmd), c.env()...)
	// Not hgo's standard output: that is the program's, or for events.
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		warn("-on-patch: %v", err)
		return
	}
	if err := bindToHgo(cmd.Process); err != nil {
		warn("-on-patch: %v", err)
	}
	h.running, h.started, h.warned = cmd, time.Now(), false
	go func() { h.done <- cmd.Wait() }()
}

// finished takes the result of the command that ran, and starts it again if
// something was saved meanwhile.
func (h *hook) finished(err error) {
	if err != nil {
		warn("-on-patch: %v", err)
	}
	h.groups = slices.DeleteFunc(append(h.groups, h.running.Process.Pid), func(pid int) bool {
		gone := !groupExists(pid)
		if gone {
			release(pid)
		}
		return gone
	})
	c := h.next
	h.running, h.next = nil, nil
	if c != nil {
		h.start(*c)
	}
}

// stop ends what the command runs, in the background too.
func (h *hook) stop() {
	if h == nil {
		return
	}
	groups := h.groups
	if h.running != nil {
		groups = append(groups, h.running.Process.Pid)
	}
	endGroups(groups)
}

// env is how the command learns about c.
func (c change) env() []string {
	event := "patched"
	if c.restarted {
		event = "restarted"
	}
	return []string{
		"HOTGRAFT_EVENT=" + event,
		"HOTGRAFT_PID=" + strconv.Itoa(c.pid),
		"HOTGRAFT_FUNCS=" + joinNames(fullNames(c.funcs), 16<<10),
		"HOTGRAFT_VARS=" + joinNames(fullNames(c.vars), 16<<10),
		"HOTGRAFT_FILES=" + joinNames(sortedOnce(c.files), 16<<10),
	}
}

// joinNames puts each name on a line of its own: names of generic functions
// have commas and spaces in them. If that takes more than limit bytes, the last
// line is "..." instead of the rest. A constant can be used by thousands of
// functions, and with a variable that is too long no command would start.
func joinNames(names []string, limit int) string {
	all := strings.Join(names, "\n")
	if len(all) <= limit {
		return all
	}
	cut := strings.LastIndexByte(all[:limit-len("...")], '\n')
	return all[:cut+1] + "..."
}
