package mmap

/*
#include <mach/mach.h>
#include <mach/mach_vm.h>
#include <sys/mman.h>
#include <libkern/OSCacheControl.h>

// hg_alloc_fixed allocates exactly at addr, failing if any page is in use.
static int hg_alloc_fixed(mach_vm_address_t addr, mach_vm_size_t size, int prot) {
	kern_return_t kr = mach_vm_allocate(mach_task_self(), &addr, size, VM_FLAGS_FIXED);
	if (kr != KERN_SUCCESS) return kr;
	if (mprotect((void *)addr, size, prot) != 0) {
		mach_vm_deallocate(mach_task_self(), addr, size);
		return -1;
	}
	return 0;
}

// hg_replace_pool maps fresh anonymous memory over the pool's BSS pages
// (VM_FLAGS_OVERWRITE). BSS has no execute permission even as a maximum;
// the new mapping does.
static int hg_replace_pool(mach_vm_address_t addr, mach_vm_size_t size) {
	return mach_vm_allocate(mach_task_self(), &addr, size, VM_FLAGS_FIXED | VM_FLAGS_OVERWRITE);
}

static int hg_make_exec(void *addr, size_t size) {
	if (mprotect(addr, size, PROT_READ | PROT_EXEC) != 0) return -1;
	sys_icache_invalidate(addr, size);
	return 0;
}
*/
import "C"

import (
	"fmt"
	"unsafe"
)

func allocFixed(addr, size uintptr, prot int) error {
	if r := C.hg_alloc_fixed(C.mach_vm_address_t(addr), C.mach_vm_size_t(size), C.int(prot)); r != 0 {
		return fmt.Errorf("mach_vm_allocate fixed: %d", int(r))
	}
	return nil
}

func makeExec(addr uintptr, size int) {
	C.hg_make_exec(unsafe.Pointer(addr), C.size_t(size))
}

func replacePool(base, size uintptr) error {
	if r := C.hg_replace_pool(C.mach_vm_address_t(base), C.mach_vm_size_t(size)); r != 0 {
		return fmt.Errorf("mach_vm_allocate overwrite: %d", int(r))
	}
	return nil
}
