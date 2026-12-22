package deploy

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"time"
)

// How long Load waits for another server to release the data directory, as
// when one container replaces another, and how often it looks.
var (
	lockWait  = 30 * time.Second
	lockRetry = 250 * time.Millisecond
)

// lockDataDir makes this process the only user of dir: two would remove
// each other's segments and overwrite each other's progress. The lock lasts
// until the returned file is closed.
func lockDataDir(ctx context.Context, dir string, logger *slog.Logger) (*os.File, error) {
	f, err := os.OpenFile(filepath.Join(dir, ".lock"), os.O_RDWR|os.O_CREATE, 0o640)
	if err != nil {
		return nil, fmt.Errorf("lock data directory: %w", err)
	}
	deadline := time.Now().Add(lockWait)
	waiting := false
	for {
		locked, err := tryLock(f)
		if err != nil {
			// Some network file systems have no locks.
			logger.Warn("could not lock the data directory; make sure no other server uses it", "directory", dir, "error", err)
			return f, nil
		}
		if locked {
			return f, nil
		}
		if !waiting {
			waiting = true
			logger.Info("waiting for another server to release the data directory", "directory", dir)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("data directory %s is in use by another Striem server; stop it, or give each server its own directory", dir)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, ctx.Err()
		case <-time.After(lockRetry):
		}
	}
}
