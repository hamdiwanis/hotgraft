//go:build unix

package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
)

// summarize prints the numbers of several files.
func summarize(files []string) error {
	var serve, tests []record
	for _, name := range files {
		f, err := os.Open(name)
		if err != nil {
			return err
		}
		s := bufio.NewScanner(f)
		s.Buffer(nil, 1<<26)
		for s.Scan() {
			var r record
			if err := json.Unmarshal(s.Bytes(), &r); err != nil {
				f.Close()
				return fmt.Errorf("%s: %w", name, err)
			}
			if r.Mode == "serve" {
				serve = append(serve, r)
			} else {
				tests = append(tests, r)
			}
		}
		f.Close()
		if err := s.Err(); err != nil {
			return err
		}
	}
	for _, part := range []struct {
		name string
		rs   []record
	}{{"Servers", serve}, {"Tests", tests}} {
		if len(part.rs) > 0 {
			fmt.Printf("\n%s\n", part.name)
			table(part.rs)
		}
	}
	return nil
}

func table(rs []record) {
	fmt.Printf("\n%-34s %8s | %-31s | %s\n", "", "", "patched, restarted, unchanged", "with -live-embeds")
	by := map[string][]record{}
	for _, r := range rs {
		k := r.Project
		if r.Mode != "serve" {
			k += " " + r.Mode
		}
		by[k] = append(by[k], r)
	}
	for _, k := range slices.Sorted(maps.Keys(by)) {
		line(k, by[k])
	}
	line("all", rs)
	for _, k := range []string{"code", "embed", "both"} {
		line("  commits with "+map[string]string{"code": "code only", "embed": "embedded files only", "both": "both"}[k], filter(rs, func(r record) bool { return r.Kind == k }))
	}
	for _, size := range [][2]int{{0, 10}, {11, 50}, {51, 200}, {201, 1 << 30}} {
		name := fmt.Sprintf("  %d to %d lines", size[0], size[1])
		if size[1] == 1<<30 {
			name = fmt.Sprintf("  more than %d lines", size[0]-1)
		}
		line(name, filter(rs, func(r record) bool { return r.Kind != "modules" && r.Lines >= size[0] && r.Lines <= size[1] }))
	}
	modules := filter(rs, func(r record) bool { return r.Kind == "modules" })
	bad := filter(rs, func(r record) bool {
		return r.Kind != "modules" && (r.Default.What == failed || r.Default.What == problem)
	})
	fmt.Printf("\nnot counted: %d commits that change go.mod, %d that hgo or the project could not run\n", len(modules), len(bad))

	for i, name := range []string{"without -live-embeds", "with -live-embeds"} {
		get := func(r record) outcome { return []outcome{r.Default, r.Embeds}[i] }
		var ms, slow []float64
		var visible, wrong, told, excused, n, ran int
		why, only := map[string]int{}, map[string]int{}
		for _, r := range judged(rs) {
			o := get(r)
			switch o.What {
			case patched:
				n++
				ms = append(ms, o.Ms)
				ran += o.Ran
				if o.Visible {
					visible++
				}
				if len(o.Wrong) > 0 {
					wrong++
					if len(o.Startup) > 0 {
						told++
					}
				}
				if len(o.Excused) > 0 {
					excused++
				}
			case restarted:
				slow = append(slow, o.Ms)
				set := map[string]bool{}
				for _, x := range o.Reasons {
					set[short(x)] = true
				}
				for x := range set {
					why[x]++
					if len(set) == 1 {
						only[x]++
					}
				}
			}
		}
		fmt.Printf("\n%s: a patch takes %.0f ms, a restart %.0f ms (medians). %d patches: %d changed an answer, %d gave another than a new start (for %d, hgo said that code ran at startup), %d excused; %d tests or requests in all\n",
			name, median(ms), median(slow), n, visible, wrong, told, excused, ran)
		keys := slices.SortedFunc(maps.Keys(why), func(a, b string) int {
			if why[a] != why[b] {
				return why[b] - why[a]
			}
			return strings.Compare(a, b)
		})
		for _, k := range keys {
			fmt.Printf("  %4d, the only reason for %3d: %s\n", why[k], only[k], k)
		}
	}
}

func filter(rs []record, f func(record) bool) []record {
	var out []record
	for _, r := range rs {
		if f(r) {
			out = append(out, r)
		}
	}
	return out
}

// judged leaves out what says nothing about hgo.
func judged(rs []record) []record {
	ok := []string{patched, restarted, unchanged}
	return filter(rs, func(r record) bool {
		return slices.Contains(ok, r.Default.What) && slices.Contains(ok, r.Embeds.What)
	})
}

func line(name string, rs []record) {
	rs = judged(rs)
	if len(rs) == 0 {
		return
	}
	col := func(get func(record) outcome) string {
		k := map[string]int{}
		for _, r := range rs {
			k[get(r).What]++
		}
		return fmt.Sprintf("%4d %3d%% %4d %3d%% %4d", k[patched], 100*k[patched]/len(rs), k[restarted], 100*k[restarted]/len(rs), k[unchanged])
	}
	fmt.Printf("%-34s %8d | %-31s | %s\n", name, len(rs), col(func(r record) outcome { return r.Default }), col(func(r record) outcome { return r.Embeds }))
}

func median(x []float64) float64 {
	if len(x) == 0 {
		return 0
	}
	slices.Sort(x)
	return x[len(x)/2]
}

var number = regexp.MustCompile(`\b\d+\b`)

// short is a reason without the names in it.
func short(reason string) string {
	head, rest, ok := strings.Cut(reason, ": ")
	if !ok {
		return number.ReplaceAllString(reason, "N")
	}
	// Names have no spaces, and what follows a comma explains.
	if _, why, ok := strings.Cut(rest, ", "); ok {
		head += ": ..., " + number.ReplaceAllString(why, "N")
	}
	return head
}
