//go:build race

package worker

func init() { skipHeapLimit = true }
