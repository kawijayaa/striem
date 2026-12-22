//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package deploy

import (
	"errors"
	"os"
	"syscall"
)

// tryLock takes an exclusive lock on f, which lasts until f is closed or
// the process ends. It reports false if another holder has it.
func tryLock(f *os.File) (bool, error) {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, syscall.EINTR):
		case errors.Is(err, syscall.EWOULDBLOCK):
			return false, nil
		default:
			return false, err
		}
	}
}
