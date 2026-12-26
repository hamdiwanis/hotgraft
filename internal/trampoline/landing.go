package trampoline

import (
	"slices"

	"github.com/hamdiwanis/hotgraft/internal/goloader/mmap"
)

// A hidden jump (hide_amd64.go) can only lead to some addresses. Its thunk is
// in a page of the code pool that has one of them. Since they are at most
// 16 MiB apart, the pool has more than one for every function.

// landing is such a page, with the thunks that are in it.
type landing struct {
	pages
	used []pages
}

var landings = map[uintptr]*landing{} // by address; nil for a page that has other code

// land returns space for a thunk of n bytes that the jump at at, in the function
// o describes, can lead to. Its size is 0 if there is none.
//
// The function's jump leads to one of its thunks now, or to none. The others
// are free: no goroutine is ever stopped in a thunk (reroute.go). So two are
// enough for any number of redirects.
func (o *original) land(at uintptr, n int) pages {
	o.thunks = slices.DeleteFunc(o.thunks, func(p pages) bool {
		if p == o.thunk {
			return false
		}
		l := landings[p.start&^(mmap.PoolAlign-1)]
		l.used = slices.DeleteFunc(l.used, func(u pages) bool { return u == p })
		return true
	})
	const apart = 16 << 20
	start, end, err := mmap.PoolRange()
	if err != nil {
		return pages{}
	}
	// From the end, since loaded code comes from the start.
	for hi := end; hi > start; hi -= min(apart, hi-start) {
		lo := hi - min(apart, hi-start)
		for p := o.hide.next(at, lo); p+uintptr(n) <= hi; {
			l := landingAt(p)
			if l == nil {
				p = o.hide.next(at, p&^(mmap.PoolAlign-1)+mmap.PoolAlign)
				continue
			}
			want, free := pages{p, uintptr(n)}, l.start+l.size
			if p+want.size <= free {
				i := slices.IndexFunc(l.used, func(u pages) bool { return p < u.start+u.size && u.start < p+want.size })
				if i < 0 {
					l.used, o.thunks = append(l.used, want), append(o.thunks, want)
					return want
				}
				free = l.used[i].start + l.used[i].size
			}
			p = o.hide.next(at, free)
		}
	}
	return pages{}
}

// landingAt returns the landing that has the address p, a new one if need be.
func landingAt(p uintptr) *landing {
	page := p &^ (mmap.PoolAlign - 1)
	l, known := landings[page]
	if !known {
		if b := mmap.PoolPage(page); b != nil {
			for i := range b {
				b[i] = 0xCC
			}
			mmap.MakeThreadJITCodeExecutable(page, len(b))
			l = &landing{pages: pages{page, uintptr(len(b))}}
		}
		landings[page] = l
	}
	return l
}
