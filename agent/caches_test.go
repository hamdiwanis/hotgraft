package agent

import (
	"fmt"
	"maps"
	"sync"
	"testing"
)

// A sync.Map is not what the mirrored types say if this fails with a new
// version of Go.
func TestEntriesOf(t *testing.T) {
	if !mirrored() {
		t.Fatal("a sync.Map is something else now")
	}
	var m sync.Map
	entriesOf(&m, func(*mapEntry) { t.Error("an entry in an empty map") })
	want := map[any]any{}
	for i := range 1000 {
		want[i], want[fmt.Sprint(i)] = fmt.Sprint(-i), i
	}
	for k, v := range want {
		m.Store(k, v)
	}
	got := map[any]any{}
	entriesOf(&m, func(e *mapEntry) { got[e.key] = e.value })
	if !maps.Equal(got, want) {
		t.Errorf("%d entries, want %d", len(got), len(want))
	}
}
