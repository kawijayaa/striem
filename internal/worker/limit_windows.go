package worker

import (
	"syscall"
	"unsafe"
)

// The structures of JOBOBJECT_EXTENDED_LIMIT_INFORMATION.
type jobLimits struct {
	perProcessUserTime, perJobUserTime int64
	flags                              uint32
	minWorkingSet, maxWorkingSet       uintptr
	activeProcesses                    uint32
	affinity                           uintptr
	priorityClass, schedulingClass     uint32
	io                                 [6]uint64
	processMemory, jobMemory           uintptr
	peakProcessMemory, peakJobMemory   uintptr
}

// limitHeap makes allocations past limit fail, which ends the process. The
// mapped segments are read-only and do not count.
func limitHeap(limit int64) {
	const (
		extendedLimits     = 9
		limitProcessMemory = 0x100
	)
	kernel := syscall.NewLazyDLL("kernel32.dll")
	// The process is in the job until it ends, so the handle stays open.
	job, _, _ := kernel.NewProc("CreateJobObjectW").Call(0, 0)
	if job == 0 {
		return
	}
	limits := jobLimits{flags: limitProcessMemory, processMemory: uintptr(limit)}
	if ok, _, _ := kernel.NewProc("SetInformationJobObject").Call(job, extendedLimits, uintptr(unsafe.Pointer(&limits)), unsafe.Sizeof(limits)); ok == 0 {
		return
	}
	self, _ := syscall.GetCurrentProcess()
	kernel.NewProc("AssignProcessToJobObject").Call(job, uintptr(self))
}

func preferOOMKill() {}
