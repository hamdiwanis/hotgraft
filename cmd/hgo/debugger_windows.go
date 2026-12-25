package main

import (
	"syscall"
	"unsafe"
)

var procCheckRemoteDebuggerPresent = kernel32.NewProc("CheckRemoteDebuggerPresent")

// debugged reports whether a debugger is attached to process pid.
func debugged(pid int) bool {
	h, err := syscall.OpenProcess(syscall.PROCESS_QUERY_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer syscall.CloseHandle(h)
	var present int32
	r, _, _ := procCheckRemoteDebuggerPresent.Call(uintptr(h), uintptr(unsafe.Pointer(&present)))
	return r != 0 && present != 0
}
