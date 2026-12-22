package worker

import (
	"os"
	"syscall"
)

// limitHeap makes allocations past limit fail, which ends the process. The
// mapped segments are read-only and do not count.
func limitHeap(limit int64) {
	var current syscall.Rlimit
	if syscall.Getrlimit(syscall.RLIMIT_DATA, &current) == nil {
		current.Cur = min(uint64(limit), current.Max)
		syscall.Setrlimit(syscall.RLIMIT_DATA, &current)
	}
}

// preferOOMKill makes the kernel end this process rather than the server
// when the container runs out of memory.
func preferOOMKill() {
	os.WriteFile("/proc/self/oom_score_adj", []byte("800"), 0)
}
