package main

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

// hgo's messages go to standard error, so the program's standard output
// stays its own. (With -json there are events as well: see events.go.) Each is one line, "hgo <mark> <text>", with details
// indented under it:
//
//	hgo › building ./cmd/server
//	hgo ● watching ./cmd/server · 3 packages · pid 4785
//	hgo ✓ patched store.Name · 31ms
//	hgo ↻ restarting (state is lost)
//	      type changed: store.Pair
//	hgo ✗ compile error
//	      store.go:13:30: undefined: x2
//
// Colors are used only when standard error is a terminal, NO_COLOR is unset
// and TERM is not "dumb" (https://no-color.org).

var (
	colorOn = useColor()
	verbose = os.Getenv("HOTGRAFT_VERBOSE") != "" // -v: timings, loaded packages, agent steps
)

func useColor() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	if os.Getenv("FORCE_COLOR") != "" {
		return true
	}
	fi, err := os.Stderr.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

const (
	cBold   = "1"
	cDim    = "2"
	cRed    = "31"
	cGreen  = "32"
	cYellow = "33"
	cBlue   = "34"
	cCyan   = "36"
)

func paint(code, s string) string {
	if !colorOn || s == "" {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

// held are -v details waiting for the status line they belong under.
var held []string

func line(mark, markColor, text string) {
	fmt.Fprintf(os.Stderr, "%s %s %s\n", paint(cDim, "hgo"), paint(markColor, mark), text)
	h := held
	held = nil
	for _, d := range h {
		detail(d)
	}
}

// step is progress: building, loading.
func step(format string, args ...any) { line("›", cDim, fmt.Sprintf(format, args...)) }

// ready says the program runs and hgo watches it.
func ready(format string, args ...any) { line("●", cCyan, fmt.Sprintf(format, args...)) }

// done is a save that is live.
func done(format string, args ...any) { line("✓", cGreen, fmt.Sprintf(format, args...)) }

// idle is a save that needed nothing.
func idle(format string, args ...any) { line("·", cDim, paint(cDim, fmt.Sprintf(format, args...))) }

// restarting is a restart and why.
func restarting(format string, args ...any) { line("↻", cYellow, fmt.Sprintf(format, args...)) }

// warn is something the user should know that does not stop hgo.
func warn(format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	line("!", cYellow, text)
	emit("warning", messageEvent{text})
}

// fail is an error.
func fail(format string, args ...any) { line("✗", cRed+";"+cBold, fmt.Sprintf(format, args...)) }

// detail prints lines under the last message, indented.
func detail(text string) {
	for _, l := range strings.Split(strings.TrimRight(text, "\n"), "\n") {
		fmt.Fprintf(os.Stderr, "      %s\n", paint(cDim, l))
	}
}

// details holds a line for verbose mode, printed under the next status
// line (the outcome it explains).
func details(format string, args ...any) {
	if verbose {
		held = append(held, fmt.Sprintf(format, args...))
	}
}

// shortName drops a symbol's package path up to the package name and
// unescapes it: example.com/app/store.(*DB).Get -> store.(*DB).Get.
func shortName(sym string) string {
	sym = strings.ReplaceAll(sym, "%2e", ".")
	end := len(sym)
	if i := strings.IndexAny(sym, "[("); i >= 0 {
		end = i
	}
	if i := strings.LastIndexByte(sym[:end], '/'); i >= 0 {
		return sym[i+1:]
	}
	return sym
}

// names lists symbols short, at most four.
func names(syms []string) string {
	var out []string
	for _, s := range syms {
		out = append(out, shortName(s))
	}
	return few(out)
}

// few lists at most four items.
func few(items []string) string {
	if n := len(items); n > 4 {
		items = append(slices.Clone(items[:4]), fmt.Sprintf("+%d more", n-4))
	}
	return strings.Join(items, ", ")
}

// ms rounds a duration for messages.
func ms(d time.Duration) string {
	if d < 10*time.Millisecond {
		return d.Round(100 * time.Microsecond).String()
	}
	return d.Round(time.Millisecond).String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}
