package main

import (
	"maps"
	"slices"
	"testing"

	"github.com/hamdiwanis/hotgraft/internal/diff"
)

func TestPastCode(t *testing.T) {
	var off *pastCode
	off.add(&diff.Result{Outdated: []string{"main.f"}}) // without the flag

	p := (&buildFlags{structs: true}).past()
	p.add(&diff.Result{Outdated: []string{"main.f", "main.f.func1"}, Constants: []string{"type:main.T"}})
	p.add(&diff.Result{Outdated: []string{"main.g"}, Closures: map[string]string{"main.f.func1": "main.f.func2"}, Kept: []string{"main.f", "main.g", "main.h"}, KeptFixed: []string{"main.h", "main.g"}})
	p.add(&diff.Result{Kept: []string{"main.b"}, KeptFixed: []string{"main.a"}})
	if got, want := slices.Sorted(maps.Keys(p.funcs)), []string{"main.f", "main.f.func2", "main.g"}; !slices.Equal(got, want) {
		t.Errorf("past functions %q, want %q", got, want)
	}
	if p.kept != "main.g" {
		t.Errorf("kept %q, want the first one, main.g", p.kept)
	}
	if !p.constants["type:main.T"] {
		t.Error("the constants of the first patch are forgotten")
	}
}

func TestMayHoldStruct(t *testing.T) {
	for layout, want := range map[string]bool{
		"type:int 8": false, "type:string 16": false, "type:bool 1": false,
		"type:any 16": true, "type:error 16": true, "type:*main.T 8": true, "type:main.T 24": true, "type:[]int 24": true, " 8": true,
	} {
		if got := mayHoldStruct(layout); got != want {
			t.Errorf("mayHoldStruct(%q) = %v, want %v", layout, got, want)
		}
	}
}
