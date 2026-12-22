//go:build !linux

package worker

func limitHeap(int64) {}

func preferOOMKill() {}
