package main

import (
	"encoding/binary"
	"syscall"
	"unsafe"
)

// debugged reports whether a debugger is attached to process pid: P_TRACED in
// what sysctl kern.proc.pid says about it.
func debugged(pid int) bool {
	const (
		ctlKern, kernProc, kernProcPID = 1, 14, 1

		traced = 0x800 // P_TRACED
		flags  = 32    // offset of kp_proc.p_flag in struct kinfo_proc (648 bytes)
	)
	mib := [4]int32{ctlKern, kernProc, kernProcPID, int32(pid)}
	var info [1024]byte
	n := uintptr(len(info))
	_, _, errno := syscall.Syscall6(syscall.SYS___SYSCTL, uintptr(unsafe.Pointer(&mib)), uintptr(len(mib)),
		uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&n)), 0, 0)
	return errno == 0 && n >= flags+4 && binary.LittleEndian.Uint32(info[flags:])&traced != 0
}
