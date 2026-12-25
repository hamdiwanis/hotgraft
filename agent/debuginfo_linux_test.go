package agent

import (
	"slices"
	"testing"
	"unsafe"

	"github.com/hamdiwanis/hotgraft/internal/proto"
	"github.com/hamdiwanis/hotgraft/internal/trampoline"
)

// listed reads the list as a debugger does, which skips the first entry.
func listed(t *testing.T) (files []string) {
	t.Helper()
	first := debugList.first.Load()
	if first == nil || *first.name != 0 {
		t.Fatal("the list does not begin with the program")
	}
	for m := first.next.Load(); m != nil; m = m.next.Load() {
		n := 0
		for *(*byte)(unsafe.Add(unsafe.Pointer(m.name), n)) != 0 {
			n++
		}
		files = append(files, unsafe.String(m.name, n))
	}
	return files
}

func TestShowFiles(t *testing.T) {
	if resp := show(&proto.View{Files: []string{"/a"}}); resp.OK || resp.Error == "" {
		t.Errorf("without -debug: %+v", resp)
	}
	if debugDynamic[0] != 0 || debugList.first.Load() != nil {
		t.Error("there is a list without -debug")
	}
	if unsafe.Offsetof(debugList.first) != 8 || unsafe.Offsetof(new(linkMap).next) != 24 {
		t.Error("the layout is not that of <link.h>")
	}

	debugInfo = "/program"
	libc := &linkMap{name: unsafe.StringData("/libc\x00")}
	debugLibs = libc
	t.Cleanup(func() { debugInfo, debugLibs, debugFiles = "", nil, nil; debugList.first.Store(nil) })
	for _, step := range []struct {
		view proto.View
		want []string
	}{
		{proto.View{Files: []string{"/a", "/b"}, Replace: true}, []string{"/a", "/b", "/libc"}},
		{proto.View{Files: []string{"/c"}}, []string{"/a", "/b", "/c", "/libc"}},
		{proto.View{}, []string{"/a", "/b", "/c", "/libc"}},
		{proto.View{Files: []string{"/d", "/e"}}, []string{"/a", "/b", "/c", "/d", "/e", "/libc"}},
		{proto.View{Files: []string{"/f"}, Replace: true}, []string{"/f", "/libc"}},
		{proto.View{Replace: true}, []string{"/libc"}},
		{proto.View{Files: []string{"/g"}}, []string{"/g", "/libc"}},
	} {
		if resp := Apply(proto.Request{View: &step.view}); !resp.OK || resp.Debugged {
			t.Fatalf("%+v: %+v", step.view, resp)
		}
		if got := listed(t); !slices.Equal(got, step.want) {
			t.Errorf("after %+v: %q, want %q", step.view, got, step.want)
		}
	}
}

// hgo asks where a patch put everything, to make the debug information of it.
func TestApplyDebug(t *testing.T) {
	greet := progPkg + ".Greet"
	if resp := Apply(request(t, "Greet")); !resp.OK || resp.Loaded != nil { // reads the symbols
		t.Fatalf("without Debug: %+v", resp)
	}
	req := request(t, "Greet", `"hello "`, `"bye "`)
	req.Debug = true
	// In the code that runs now, and behind the jump: that is no reason to
	// refuse the patch.
	places := append([]uintptr{hostSyms[greet]}, loadedFuncs[greet]...)
	clear := breakAt(t, places[len(places)-1]+40)
	resp := Apply(req)
	clear()
	t.Cleanup(func() { apply(t, request(t, "Greet")) })
	l := resp.Loaded
	if !resp.OK || l == nil {
		t.Fatalf("%+v", resp)
	}
	if !slices.Equal(l.Breakpoints, []string{greet}) {
		t.Errorf("breakpoints in the old code of %q, want Greet", l.Breakpoints)
	}
	to := loadedFuncs[greet][len(loadedFuncs[greet])-1]
	if l.Funcs[greet] != uint64(to) || l.Text == 0 || uint64(to) < l.Text {
		t.Errorf("Greet is at %#x, from %#x on; want %#x", l.Funcs[greet], l.Text, to)
	}
	for _, from := range places {
		if !slices.Contains(l.Jumps, [2]uint64{uint64(from), uint64(to)}) {
			t.Errorf("no jump from %#x to %#x in %#x", from, to, l.Jumps)
		}
	}
	if trampoline.HasBreakpoint(to) {
		t.Error("a breakpoint in the new code")
	}
	if l.List != uint64(uintptr(unsafe.Pointer(&debugDynamic))) {
		t.Error("the list is somewhere else")
	}

	// Of a patch that is refused, nothing runs.
	req = request(t, "Greet", `"hello "`, `"hi "`)
	req.Debug = true
	defer breakAt(t, places[0])()
	if resp := Apply(req); resp.OK || resp.Loaded != nil && len(resp.Loaded.Funcs) > 0 {
		t.Errorf("with a breakpoint: %+v", resp)
	}
}
