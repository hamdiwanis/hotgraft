package main

import (
	"maps"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/diff"
	"github.com/hamdiwanis/hotgraft/internal/proto"
)

// A function that has to be left, and whose signature changed as well, can only
// be left for good with its callers.
func TestLeave(t *testing.T) {
	r := &diff.Replaced{Funcs: map[string]string{"main.f": "main.f", "main.g": "main.g"}}
	callers := map[string]string{"main.a": "main.f", "main.b": "main.g"}
	for _, tc := range []struct{ left, want map[string]string }{
		{map[string]string{"main.f": "why"}, map[string]string{"main.f": "why", "main.a": "why", "main.b": "why"}},
		{map[string]string{"main.f": "why", "main.b": "b"}, map[string]string{"main.f": "why", "main.a": "why", "main.b": "b"}},
		{map[string]string{"main.x": "why"}, map[string]string{"main.x": "why"}},
		{nil, nil},
	} {
		req := proto.Request{Leave: callers, Left: maps.Clone(tc.left)}
		leave(&req, r)
		if !maps.Equal(req.Left, tc.want) {
			t.Errorf("%v: %v, want %v", tc.left, req.Left, tc.want)
		}
	}
}
