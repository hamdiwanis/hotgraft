package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")
	procTerminateJobObject       = kernel32.NewProc("TerminateJobObject")
)

// jobExtendedLimitInformation is JOBOBJECT_EXTENDED_LIMIT_INFORMATION (64-bit).
type jobExtendedLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
	IoInfo                  [6]uint64
	ProcessMemoryLimit      uintptr
	JobMemoryLimit          uintptr
	PeakProcessMemoryUsed   uintptr
	PeakJobMemoryUsed       uintptr
}

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x2000
	processSetQuota                   = 0x0100
	processTerminate                  = 0x0001
)

// jobs has a job for every program hgo starts, by the program's process id.
// What the program starts is in the job too. Windows doesn't end child
// processes with their parent, so without it a program would keep running if
// hgo were killed or its console closed. The handles are never closed: the
// system closes them when hgo exits, which ends the programs too.
var jobs struct {
	sync.Mutex
	of map[int]syscall.Handle
}

// bindToHgo makes p, and what it starts, end when hgo ends.
func bindToHgo(p *os.Process) error {
	h, _, err := procCreateJobObjectW.Call(0, 0)
	if h == 0 {
		return fmt.Errorf("CreateJobObject: %w", err)
	}
	job := syscall.Handle(h)
	info := jobExtendedLimitInformation{LimitFlags: jobObjectLimitKillOnJobClose}
	if r, _, err := procSetInformationJobObject.Call(h, jobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info)); r == 0 {
		syscall.CloseHandle(job)
		return fmt.Errorf("SetInformationJobObject: %w", err)
	}
	ph, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(p.Pid))
	if err != nil {
		syscall.CloseHandle(job)
		return fmt.Errorf("OpenProcess: %w", err)
	}
	defer syscall.CloseHandle(ph)
	if r, _, err := procAssignProcessToJobObject.Call(h, uintptr(ph)); r == 0 {
		syscall.CloseHandle(job)
		return fmt.Errorf("AssignProcessToJobObject: %w", err)
	}
	jobs.Lock()
	defer jobs.Unlock()
	if jobs.of == nil {
		jobs.of = map[int]syscall.Handle{}
	}
	jobs.of[p.Pid] = job
	return nil
}

// release is not needed here: a job goes by the process, not by its id.
func release(pid int) {}

// interruptReachesChild reports whether an interrupt hgo received also went
// to the program: Ctrl-C reaches every process attached to the console.
func interruptReachesChild() bool { return true }

// isTerminal reports whether fd is a console.
func isTerminal(fd uintptr) bool {
	var mode uint32
	return syscall.GetConsoleMode(syscall.Handle(fd), &mode) == nil
}

// linkFolder makes link lead to folder. Windows allows symbolic links only in
// developer mode, but junctions always.
func linkFolder(folder, link string) error {
	if os.Symlink(folder, link) == nil {
		return nil
	}
	c := exec.Command("cmd")
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd /d /c mklink /J "` + link + `" "` + folder + `"`}
	if out, err := c.CombinedOutput(); err != nil {
		return fmt.Errorf("mklink: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// shellCommand returns a command that runs line in the shell. cmd.exe does not
// read its command line as other programs do: with /s it takes what is between
// the first quote and the last as it is.
func shellCommand(line string) *exec.Cmd {
	shell := os.Getenv("ComSpec")
	if shell == "" {
		shell = "cmd.exe"
	}
	c := exec.Command(shell)
	c.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /d /s /c "` + line + `"`}
	return c
}

// groupExists is not needed here: the command's job ends what it left in the
// background when hgo exits.
func groupExists(pid int) bool { return false }

// endGroups leaves the commands to their jobs, which end them when hgo exits.
func endGroups(pids []int) {}

// shield keeps Ctrl-C in the console from a command that hgo starts.
func shield(c *exec.Cmd) {
	c.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// signalGroup ends a process that was started with shield, and with bindToHgo
// those that it started. Windows has no signals.
func signalGroup(p *os.Process, sig os.Signal) {
	jobs.Lock()
	job := jobs.of[p.Pid]
	jobs.Unlock()
	if job != 0 {
		if r, _, _ := procTerminateJobObject.Call(uintptr(job), 1); r != 0 {
			return
		}
	}
	_ = p.Kill()
}
