//go:build !linux && !windows

package worker

func limitHeap(int64) {}

func preferOOMKill() {}
