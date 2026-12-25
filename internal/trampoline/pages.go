package trampoline

import (
	"cmp"
	"slices"
)

// pages is a range of whole pages.
type pages struct{ start, size uintptr }

// pagesOf returns the pages of the given size that ws are in, each once, and
// those next to each other as one range.
func pagesOf(ws []*write, size uintptr) []pages {
	var ps []pages
	for _, w := range ws {
		start := w.addr &^ (size - 1)
		end := (w.addr + uintptr(len(w.b)) + size - 1) &^ (size - 1)
		ps = append(ps, pages{start, end - start})
	}
	slices.SortFunc(ps, func(a, b pages) int { return cmp.Compare(a.start, b.start) })
	out := ps[:0]
	for _, p := range ps {
		if n := len(out) - 1; n >= 0 && p.start <= out[n].start+out[n].size {
			out[n].size = max(out[n].size, p.start+p.size-out[n].start)
			continue
		}
		out = append(out, p)
	}
	return out
}
