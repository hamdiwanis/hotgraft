package main

import (
	"net/http"
	"sort"
)

func health(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("ok\n"))
}

func sum(m map[string]int) int {
	t := 0
	for _, v := range m {
		t += v
	}
	return t
}

// TopN returns the n keys with the highest counts.
func TopN[K comparable](m map[K]int, n int) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return m[keys[i]] > m[keys[j]] })
	if len(keys) > n {
		keys = keys[:n]
	}
	return keys
}

// Ring keeps the last few items pushed.
type Ring[T any] struct {
	items []T
	max   int
}

func NewRing[T any](max int) *Ring[T] { return &Ring[T]{max: max} }

func (r *Ring[T]) Push(v T) {
	r.items = append(r.items, v)
	if len(r.items) > r.max {
		r.items = r.items[1:]
	}
}

func (r *Ring[T]) Items() []T { return append([]T(nil), r.items...) }
