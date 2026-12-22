//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package deploy

import "os"

func tryLock(*os.File) (bool, error) { return true, nil }
