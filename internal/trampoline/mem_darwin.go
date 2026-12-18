package trampoline

/*
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <libkern/OSCacheControl.h>
#include <string.h>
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
*/
import "C"

import (
	"fmt"
	"unsafe"
)

var darwinSteps = map[C.int]string{1: "mach_vm_allocate", 2: "mach_vm_protect rx", 3: "mach_vm_remap"}

func writeCode(addr uintptr, b []byte) (string, error) {
	var step C.int
	kr := C.hg_write(unsafe.Pointer(addr), unsafe.Pointer(&b[0]), C.size_t(len(b)), &step)
	if kr != C.KERN_SUCCESS {
		return "", fmt.Errorf("trampoline: %s failed: kern_return_t %d", darwinSteps[step], int(kr))
	}
	return "darwin copy page + mach_vm_remap", nil
}
