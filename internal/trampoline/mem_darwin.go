package trampoline

/*
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <libkern/OSCacheControl.h>
#include <string.h>
#include <stdlib.h>
#include <unistd.h>

// hg_write replaces n bytes of code at addr with src without ever making the
// code page non-executable.
//
// On Apple Silicon a page cannot be writable and executable at once, and
// pages are 16 KiB, so the page holding the target usually also holds other
// code, possibly this function itself. Making it RW for the copy would fault
// any thread running there. Instead we:
//   1. allocate a scratch region and copy the original pages into it,
//   2. apply the patch to the copy and make the copy read+execute,
//   3. mach_vm_remap the copy over the original address (VM_FLAGS_OVERWRITE),
//      which swaps the mapping under the VM map lock in one step,
//   4. drop the scratch alias and invalidate the instruction cache.
// Returns KERN_SUCCESS, or the failing kern_return_t with *step set.
static kern_return_t hg_write(void *addr, const void *src, size_t n, int *step) {
	mach_vm_address_t page = (mach_vm_address_t)getpagesize();
	mach_vm_address_t start = (mach_vm_address_t)addr & ~(page - 1);
	mach_vm_address_t end = ((mach_vm_address_t)addr + n + page - 1) & ~(page - 1);
	mach_vm_size_t size = end - start;
	task_t self = mach_task_self();
	kern_return_t kr;

	mach_vm_address_t scratch = 0;
	*step = 1;
	kr = mach_vm_allocate(self, &scratch, size, VM_FLAGS_ANYWHERE);
	if (kr != KERN_SUCCESS) return kr;

	memcpy((void *)scratch, (void *)start, size);
	memcpy((void *)(scratch + ((mach_vm_address_t)addr - start)), src, n);

	*step = 2;
	kr = mach_vm_protect(self, scratch, size, FALSE, VM_PROT_READ | VM_PROT_EXECUTE);
	if (kr != KERN_SUCCESS) goto out;

	*step = 3;
	mach_vm_address_t target = start;
	vm_prot_t cur, max;
	kr = mach_vm_remap(self, &target, size, 0, VM_FLAGS_FIXED | VM_FLAGS_OVERWRITE,
		self, scratch, FALSE, &cur, &max, VM_INHERIT_COPY);
	if (kr != KERN_SUCCESS) goto out;

	sys_icache_invalidate((void *)start, size);
out:
	mach_vm_deallocate(self, scratch, size);
	return kr;
}

// hg_write_args and hg_write_tramp let hg_write run through
// runtime.asmcgocall while the world is stopped, where an ordinary cgo call
// (which talks to the scheduler) is not allowed.
struct hg_write_args {
	void *addr;
	const void *src;
	size_t n;
	int step;
	kern_return_t kr;
};

// hg_write_inplace writes n bytes at addr in place (amd64). VM_PROT_COPY
// gives the task a private copy of the page that may be made writable even
// though __TEXT's maximum protection is read+execute. The page stays
// executable throughout. When the bytes fit in the aligned 8-byte word at
// addr they are written with one atomic store.
static kern_return_t hg_write_inplace(void *addr, const void *src, size_t n, int *step) {
	mach_vm_address_t page = (mach_vm_address_t)getpagesize();
	mach_vm_address_t start = (mach_vm_address_t)addr & ~(page - 1);
	mach_vm_address_t end = ((mach_vm_address_t)addr + n + page - 1) & ~(page - 1);
	task_t self = mach_task_self();
	*step = 4;
	kern_return_t kr = mach_vm_protect(self, start, end - start, FALSE,
		VM_PROT_READ | VM_PROT_WRITE | VM_PROT_EXECUTE | VM_PROT_COPY);
	if (kr != KERN_SUCCESS) return kr;
	if (((mach_vm_address_t)addr & 7) == 0 && n <= 8) {
		unsigned long long w;
		memcpy(&w, addr, 8);
		memcpy(&w, src, n);
		__atomic_store_n((unsigned long long *)addr, w, __ATOMIC_SEQ_CST);
	} else {
		memcpy(addr, src, n);
	}
	*step = 5;
	return mach_vm_protect(self, start, end - start, FALSE, VM_PROT_READ | VM_PROT_EXECUTE);
}

void hg_write_tramp(void *p) {
	struct hg_write_args *a = p;
	a->kr = hg_write_inplace(a->addr, a->src, a->n, &a->step);
}

void hg_remap_tramp(void *p) {
	struct hg_write_args *a = p;
	a->kr = hg_write(a->addr, a->src, a->n, &a->step);
}
*/
import "C"

import (
	"fmt"
	"runtime"
	"unsafe"
)

var darwinSteps = map[C.int]string{1: "mach_vm_allocate", 2: "mach_vm_protect rx", 3: "mach_vm_remap", 4: "mach_vm_protect rwx copy", 5: "mach_vm_protect rx"}

//go:linkname asmcgocall runtime.asmcgocall
func asmcgocall(fn, arg unsafe.Pointer) int32

// writeCode writes ws. After an error, done tells which were written.
func writeCode(ws []*write) (string, error) {
	// amd64: a 5-byte JMP may cover more than one instruction, so no
	// goroutine may be paused inside it: stop the world (as on Linux), check
	// (quiesce.go) and write in place from the system stack. Resuming from the
	// stop goes through the kernel, which serializes each core before it runs
	// the new bytes (Intel's rule for cross-modifying code). arm64 stops the
	// world only when there is something to check (the far jump, which covers
	// five instructions, or the old function's stub) and swaps the page.
	var free, quiet []*write
	for _, w := range ws {
		if runtime.GOARCH == "amd64" || w.g.any() {
			quiet = append(quiet, w)
		} else {
			free = append(free, w)
		}
	}
	mode := "darwin copy page + mach_vm_remap"
	for _, w := range free {
		var step C.int
		kr := C.hg_write(unsafe.Pointer(w.addr), unsafe.Pointer(&w.b[0]), C.size_t(len(w.b)), &step)
		if kr != C.KERN_SUCCESS {
			return "", fmt.Errorf("trampoline: %s failed: kern_return_t %d", darwinSteps[step], int(kr))
		}
		w.done = true
	}
	if len(quiet) == 0 {
		return mode, nil
	}

	tramp, mode := C.hg_write_tramp, "darwin stop-the-world, vm_protect copy rwx then rx"
	if runtime.GOARCH == "arm64" {
		tramp, mode = C.hg_remap_tramp, "darwin stop-the-world, copy page + mach_vm_remap"
	}
	mem := C.malloc(C.size_t(len(quiet)) * C.size_t(unsafe.Sizeof(C.struct_hg_write_args{})))
	defer C.free(mem)
	args := unsafe.Slice((*C.struct_hg_write_args)(mem), len(quiet))
	for i, w := range quiet {
		src := C.CBytes(w.b)
		defer C.free(src)
		args[i] = C.struct_hg_write_args{addr: unsafe.Pointer(w.addr), src: src, n: C.size_t(len(w.b))}
	}
	failed, writable := -1, -1 // indexes: a pointer store may need a write barrier
	err := whenQuiet(quiet, func() bool {
		for i, w := range quiet {
			if !w.ready() {
				continue
			}
			asmcgocall(unsafe.Pointer(tramp), unsafe.Pointer(&args[i]))
			switch {
			case args[i].kr == C.KERN_SUCCESS:
			case args[i].step == 5:
				writable = i // the jump is in place; only the page stays writable
			default:
				failed = i
				return false
			}
			w.done = true
		}
		return true
	})
	if err != nil {
		return "", err
	}
	if failed >= 0 {
		return "", fmt.Errorf("trampoline: %s failed: kern_return_t %d", darwinSteps[args[failed].step], int(args[failed].kr))
	}
	if writable >= 0 {
		mode += fmt.Sprintf(" (page left writable: kern_return_t %d)", int(args[writable].kr))
	}
	return mode, nil
}
