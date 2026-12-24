//go:build !unix && !windows

package store

import "os"

func mapFile(path string) ([]byte, error) { return os.ReadFile(path) }

func unmapFile([]byte) {}
