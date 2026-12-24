//go:build unix

package worker

import (
	"os"
	"syscall"
	"testing"
)

func suspend(t *testing.T, pid int) func() {
	t.Helper()
	process, err := os.FindProcess(pid)
	if err == nil {
		err = process.Signal(syscall.SIGSTOP)
	}
	if err != nil {
		t.Fatal(err)
	}
	return func() { process.Signal(syscall.SIGKILL) }
}
