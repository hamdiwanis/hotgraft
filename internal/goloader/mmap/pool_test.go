//go:build (darwin && (arm64 || amd64)) || linux || windows

package mmap

import (
	"runtime"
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

// Without free memory within reach, data goes into the pool.
func TestMapDataPool(t *testing.T) {
	before, _ := PoolUsage()
	prot := 3 // PROT_READ|PROT_WRITE
	if runtime.GOOS == "windows" {
		prot = 4 // PAGE_READWRITE
	}
	b, err := mapData(int(PoolAlign)+1, prot, 0)
	if err != nil || !inPool(b) || len(b) != int(PoolAlign)+1 {
		t.Fatalf("%d bytes, in the pool: %v (%v)", len(b), inPool(b), err)
	}
	b[0], b[PoolAlign] = 1, 2
	if now, _ := PoolUsage(); now != before+2*PoolAlign {
		t.Errorf("%d bytes more in use, want %d", now-before, 2*PoolAlign)
	}
	if err := Munmap(b); err != nil {
		t.Error(err)
	}
}
