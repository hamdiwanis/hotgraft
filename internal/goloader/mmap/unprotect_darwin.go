package mmap

/*
#include <mach/mach.h>
#include <mach/mach_vm.h>

// hg_data_prot returns the protection of the memory at addr, -1 if there is
// none.
static int hg_data_prot(mach_vm_address_t addr) {
	mach_vm_address_t at = addr;
	mach_vm_size_t size = 0;
	vm_region_basic_info_data_64_t info;
	mach_msg_type_number_t count = VM_REGION_BASIC_INFO_COUNT_64;
	mach_port_t object = MACH_PORT_NULL;
	kern_return_t kr = mach_vm_region(mach_task_self(), &at, &size, VM_REGION_BASIC_INFO_64,
		(vm_region_info_t)&info, &count, &object);
	return kr != KERN_SUCCESS || at > addr ? -1 : info.protection;
}

static int hg_protect_data(mach_vm_address_t addr, mach_vm_size_t size, int prot) {
	return mach_vm_protect(mach_task_self(), addr, size, FALSE, prot);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
)

// Unprotect makes read-only data of the program writable, and restore puts it
// back as it was (a hotgraft addition, for link/methods.go). Go's read-only
// data is in __DATA_CONST, which the dynamic linker made read-only after it
// had relocated it. restore must not have the address of a type in it, which
// internal/heap would take for a sign that something uses the type, and a page
// can begin with one. So it keeps the complement.
func Unprotect(addr, size uintptr) (restore func() error, err error) {
	page := uintptr(os.Getpagesize())
	start := addr &^ (page - 1)
	size = (addr+size+page-1)&^(page-1) - start
	hidden := ^start
	protect := func(prot C.int) error {
		if kr := C.hg_protect_data(C.mach_vm_address_t(^hidden), C.mach_vm_size_t(size), prot); kr != 0 {
			return fmt.Errorf("mach_vm_protect: kern_return_t %d", int(kr))
		}
		return nil
	}
	old := C.hg_data_prot(C.mach_vm_address_t(start))
	switch {
	case old < 0:
		return nil, errors.New("mach_vm_region: not mapped")
	case old&C.VM_PROT_WRITE != 0:
		return func() error { return nil }, nil
	}
	// VM_PROT_COPY: this process gets a copy of the pages that it may write.
	if err := protect(C.VM_PROT_READ | C.VM_PROT_WRITE | C.VM_PROT_COPY); err != nil {
		return nil, err
	}
	return func() error { return protect(old) }, nil
}
