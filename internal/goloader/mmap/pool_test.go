//go:build (darwin && (arm64 || amd64)) || linux || windows

package mmap

import (
	"testing"
	"unsafe"
)

// What is loaded goes around the pages that PoolPage gave away.
func TestPoolPage(t *testing.T) {
	start, end, err := PoolRange()
	if err != nil {
		t.Fatal(err)
	}
	addr := func(b []byte) uintptr { return uintptr(unsafe.Pointer(&b[0])) }
	first, err := poolAlloc(1)
	if err != nil || addr(first) != start {
		t.Fatalf("the first is at %#x (%v), want %#x", addr(first), err, start)
	}
	if PoolPage(start) != nil || PoolPage(start-1) != nil || PoolPage(end) != nil {
		t.Error("got a page that is in use, or outside")
	}
	used, _ := PoolUsage()
	for _, n := range []uintptr{3, 6, 5} { // pages from the start
		b := PoolPage(start + n*PoolAlign + 100)
		if b == nil || addr(b) != start+n*PoolAlign || len(b) != int(PoolAlign) {
			t.Fatalf("page %d: %d bytes", n, len(b))
		}
		if PoolPage(addr(b)) != nil {
			t.Errorf("page %d twice", n)
		}
	}
	if now, _ := PoolUsage(); now != used+3*PoolAlign {
		t.Errorf("%d bytes in use, want %d", now, used+3*PoolAlign)
	}
	for _, tc := range []struct{ size, at uintptr }{{2, 1}, {1, 4}, {2, 7}, {1, 9}} {
		b, err := poolAlloc(int(tc.size * PoolAlign))
		if err != nil || addr(b) != start+tc.at*PoolAlign {
			t.Errorf("%d pages: page %d (%v), want %d", tc.size, (addr(b)-start)/PoolAlign, err, tc.at)
		}
	}
	if now, _ := PoolUsage(); now != 10*PoolAlign {
		t.Errorf("%d bytes in use, want %d", now, 10*PoolAlign)
	}
}
