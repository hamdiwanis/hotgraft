package trampoline

/*
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <libkern/OSCacheControl.h>
#include <string.h>
#include <stdlib.h>
#include <unistd.h>

// hg_write replaces n bytes of code at addr with src, if they are want, without
// ever making the code page non-executable.
//
// On Apple Silicon a page cannot be writable and executable at once, and
// pages are 16 KiB, so the page holding the target usually also holds other
// code, possibly this function itself. Making it RW for the copy would fault
// any thread running there. Instead we:
//   1. allocate a scratch region and copy the original pages into it,
//   2. compare the copy with want (NULL: with nothing), apply the patch to it
//      and make it read+execute,
//   3. mach_vm_remap the copy over the original address (VM_FLAGS_OVERWRITE),
//      which swaps the mapping under the VM map lock in one step,
//   4. drop the scratch alias and invalidate the instruction cache.
// A breakpoint that a debugger sets between 2 and 3 is lost. That takes some
// microseconds, and there is no way to compare and swap a page.
// Returns KERN_SUCCESS, or the failing kern_return_t with *step set.
static kern_return_t hg_write(void *addr, const void *src, const void *want, size_t n, int *step) {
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
	void *copy = (void *)(scratch + ((mach_vm_address_t)addr - start));
	if (want != NULL && memcmp(copy, want, n) != 0) {
		*step = 6;
		kr = KERN_FAILURE;
		goto out;
	}
	memcpy(copy, src, n);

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

// hg_remap_tramp and hg_protect_tramp run through runtime.asmcgocall while the
// world is stopped, where an ordinary cgo call (which talks to the scheduler)
// is not allowed.
struct hg_write_args {
	void *addr;
	const void *src;
	const void *want;
	size_t n;
	int step;
	kern_return_t kr;
};

void hg_remap_tramp(void *p) {
	struct hg_write_args *a = p;
	a->kr = hg_write(a->addr, a->src, a->want, a->n, &a->step);
}

struct hg_protect_args {
	mach_vm_address_t start;
	mach_vm_size_t size;
	vm_prot_t prot;
	kern_return_t kr;
};

void hg_protect_tramp(void *p) {
	struct hg_protect_args *a = p;
	a->kr = mach_vm_protect(mach_task_self(), a->start, a->size, FALSE, a->prot);
}
*/
import "C"

import (
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

var darwinSteps = map[C.int]string{1: "mach_vm_allocate", 2: "mach_vm_protect rx", 3: "mach_vm_remap"}

//go:linkname asmcgocall runtime.asmcgocall
func asmcgocall(fn, arg unsafe.Pointer) int32

// writeCode writes ws. After an error, done tells which were written.
//
// amd64: a 5-byte JMP may cover more than one instruction, so no goroutine may
// be paused inside it: the world is stopped (as on Linux), the code checked
// (quiesce.go) and written in place. arm64 stops the world only when there is
// something to check (the old function's stub, or write.left), or if several
// writes have to appear at once, values (values.go) among them, and swaps the
// page.
func writeCode(ws []*write) (string, error) {
	if runtime.GOARCH == "amd64" {
		return writeInPlace(ws)
	}
	var quiet []*write
	for _, w := range ws {
		if w.done {
			continue // by an earlier attempt
		}
		if w.g.any() || w.left || w.all && (len(ws) > 1 || len(setting.list) > 0) {
			quiet = append(quiet, w)
			continue
		}
		args := newWriteArgs(w)
		kr := C.hg_write(args.addr, args.src, args.want, args.n, &args.step)
		step := args.step
		freeWriteArgs(args)
		if kr != C.KERN_SUCCESS {
			return "", remapError(w, step, kr)
		}
		w.done = true
	}
	if len(quiet) == 0 {
		return "darwin copy page + mach_vm_remap", nil
	}
	all := make([]*C.struct_hg_write_args, len(quiet))
	for i, w := range quiet {
		all[i] = newWriteArgs(w)
		defer freeWriteArgs(all[i])
	}
	at := -1 // an index: a pointer store may need a write barrier
	err := whenQuiet(quiet, func() verdict {
		for i, w := range quiet {
			if !w.ready() {
				continue
			}
			asmcgocall(unsafe.Pointer(C.hg_remap_tramp), unsafe.Pointer(all[i]))
			if all[i].kr != C.KERN_SUCCESS {
				at = i
				return failed
			}
			w.done = true
		}
		return fine
	})
	if err != nil {
		return "", err
	}
	if at >= 0 {
		return "", remapError(quiet[at], all[at].step, all[at].kr)
	}
	return "darwin stop-the-world, copy page + mach_vm_remap", nil
}

// newWriteArgs returns hg_write's arguments for w, in C's memory.
func newWriteArgs(w *write) *C.struct_hg_write_args {
	args := (*C.struct_hg_write_args)(C.calloc(1, C.size_t(unsafe.Sizeof(C.struct_hg_write_args{}))))
	args.addr, args.src, args.n = unsafe.Pointer(w.addr), C.CBytes(w.b), C.size_t(len(w.b))
	if w.want != nil {
		args.want = C.CBytes(w.want)
	}
	return args
}

func freeWriteArgs(args *C.struct_hg_write_args) {
	C.free(unsafe.Pointer(args.src))
	C.free(unsafe.Pointer(args.want))
	C.free(unsafe.Pointer(args))
}

// remapError is why hg_write did not write w.
func remapError(w *write, step C.int, kr C.kern_return_t) error {
	if step != 6 {
		return fmt.Errorf("trampoline: %s failed: kern_return_t %d", darwinSteps[step], int(kr))
	}
	if err := look(w.addr, w.want).err(); err != nil {
		return err
	}
	return ErrBreakpoint // cleared again meanwhile
}

// writeInPlace makes the pages that ws are in writable and writes them, with
// the world stopped. VM_PROT_COPY gives the program a private copy of a page
// that may be made writable even though __TEXT's maximum protection is
// read+execute. The pages stay executable throughout. Resuming from the stop
// goes through the kernel, which serializes each core before it runs the new
// bytes (Intel's rule for cross-modifying code).
func writeInPlace(ws []*write) (string, error) {
	ps := pagesOf(ws, uintptr(syscall.Getpagesize()))
	size := unsafe.Sizeof(C.struct_hg_protect_args{})
	mem := C.calloc(C.size_t(2*len(ps)), C.size_t(size))
	defer C.free(mem)
	args := unsafe.Slice((*C.struct_hg_protect_args)(mem), 2*len(ps))
	open, shut := args[:len(ps)], args[len(ps):]
	for i, p := range ps {
		open[i] = C.struct_hg_protect_args{start: C.mach_vm_address_t(p.start), size: C.mach_vm_size_t(p.size),
			prot: C.VM_PROT_READ | C.VM_PROT_WRITE | C.VM_PROT_EXECUTE | C.VM_PROT_COPY}
		shut[i] = open[i]
		shut[i].prot = C.VM_PROT_READ | C.VM_PROT_EXECUTE
	}
	protect := func(a *C.struct_hg_protect_args) bool {
		asmcgocall(unsafe.Pointer(C.hg_protect_tramp), unsafe.Pointer(a))
		return a.kr == C.KERN_SUCCESS
	}
	var kr1, kr2 C.kern_return_t
	err := whenQuiet(ws, func() verdict {
		for i := range open {
			if !protect(&open[i]) {
				kr1 = open[i].kr
				for j := range shut[:i] {
					protect(&shut[j])
				}
				return failed
			}
		}
		v := storeAll(ws)
		for i := range shut {
			if !protect(&shut[i]) {
				kr2 = shut[i].kr
			}
		}
		return v
	})
	if err != nil {
		return "", err
	}
	if kr1 != C.KERN_SUCCESS {
		return "", fmt.Errorf("trampoline: mach_vm_protect rwx copy failed: kern_return_t %d", int(kr1))
	}
	mode := "darwin stop-the-world, vm_protect copy rwx then rx"
	if kr2 != C.KERN_SUCCESS {
		// The jumps are in place; only a page stays writable.
		mode += fmt.Sprintf(" (page left writable: kern_return_t %d)", int(kr2))
	}
	return mode, nil
}
