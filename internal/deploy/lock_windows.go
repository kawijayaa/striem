package deploy

import (
	"errors"
	"os"
	"syscall"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

// tryLock takes an exclusive lock on f, which lasts until f is closed or
// the process ends. It reports false if another holder has it.
func tryLock(f *os.File) (bool, error) {
	const (
		failImmediately = 0x1
		exclusive       = 0x2
		lockViolation   = syscall.Errno(33)
	)
	// The byte is far past the end, so the file can still be read.
	at := syscall.Overlapped{OffsetHigh: 0x7fffffff}
	ok, _, err := lockFileEx.Call(f.Fd(), failImmediately|exclusive, 0, 1, 0, uintptr(unsafe.Pointer(&at)))
	switch {
	case ok != 0:
		return true, nil
	case errors.Is(err, lockViolation), errors.Is(err, syscall.ERROR_IO_PENDING):
		return false, nil
	default:
		return false, os.NewSyscallError("LockFileEx", err)
	}
}
