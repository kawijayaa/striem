package worker

import (
	"os"
	"syscall"
	"testing"
)

func suspend(t *testing.T, pid int) func() {
	t.Helper()
	const suspendResume = 0x0800
	handle, err := syscall.OpenProcess(suspendResume, false, uint32(pid))
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.CloseHandle(handle)
	if status, _, _ := syscall.NewLazyDLL("ntdll.dll").NewProc("NtSuspendProcess").Call(uintptr(handle)); status != 0 {
		t.Fatalf("NtSuspendProcess: %#x", status)
	}
	return func() {
		if process, err := os.FindProcess(pid); err == nil {
			process.Kill()
		}
	}
}
