package main

import (
	_ "embed"
	"fmt"
	"slices"
	"strings"
)

//go:embed expected.txt
var expectedList string

// expected has the programs that hgo does not patch: for a mode and a program,
// a part of each of the reasons.
type expected map[[2]string][]string

// parseExpected reads expected.txt, which describes its format.
func parseExpected(text string) (expected, error) {
	want := expected{}
	var modes, reasons []string
	for i, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if heading, ok := strings.CutPrefix(line, "== "); ok {
			list, why, ok := strings.Cut(heading, ": ")
			modes, reasons = strings.Fields(list), strings.Split(why, "; ")
			if !ok || len(modes) == 0 || slices.ContainsFunc(modes, func(m string) bool { return m != "new" && m != "all" }) {
				return nil, fmt.Errorf("expected.txt:%d: a heading is == MODES: REASONS, such as == new all: -race", i+1)
			}
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if len(reasons) == 0 {
			return nil, fmt.Errorf("expected.txt:%d: %s is under no heading", i+1, line)
		}
		for _, mode := range modes {
			key := [2]string{mode, line}
			want[key] = append(want[key], reasons...)
		}
	}
	return want, nil
}

// skips reports whether a program is not worth running.
func (want expected) skips(name, mode string) bool {
	return slices.Contains(want[[2]string{mode, name}], skipped)
}

// judge reports whether an outcome is a failure, and what there is to say
// about it.
func (want expected) judge(name, mode string, o outcome) (bad bool, text string) {
	reasons, listed := want[[2]string{mode, name}]
	switch o.kind {
	case restarted, refused:
		if !listed {
			return true, o.String() + " (not in expected.txt)"
		}
		for _, r := range o.reasons {
			if !slices.ContainsFunc(reasons, func(part string) bool { return strings.Contains(r, part) }) {
				return false, "another reason than in expected.txt: " + r
			}
		}
	case different, broken:
		return true, o.String()
	case skipped:
		if !listed {
			return false, o.String()
		}
	default:
		if listed {
			return false, "patches now, so it can go from expected.txt: " + strings.Join(reasons, "; ")
		}
	}
	return false, ""
}
