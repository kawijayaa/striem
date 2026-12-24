package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/kawijayaa/striem/internal/api"
	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/ingest"
	"github.com/kawijayaa/striem/internal/progress"
	"github.com/kawijayaa/striem/internal/query"
	"github.com/kawijayaa/striem/internal/worker"
	"github.com/kawijayaa/striem/web"
)

// queryMemory is what the query workers' heaps may take together.
const queryMemory = 2 << 30

// workspace serves the files that are open. It keeps the data directory
// locked while it exists, so opening others never waits for itself.
type workspace struct {
	logger  *slog.Logger
	server  *api.Server
	dataDir string
	lock    *os.File

	// closing ends an import that is under way when the window closes.
	closing context.Context
	close   context.CancelFunc

	opening sync.Mutex // held while files are opened and the old ones closed
	queries *queries   // nil while no files are open
	used    []deploy.Segment

	exporting sync.Mutex // held during an export
}

func defaultDataDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "striem-desktop"), nil
}

func newWorkspace(dataDir string, logger *slog.Logger) (*workspace, error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	lock, err := deploy.LockDir(ctx, dataDir, logger)
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, errors.New("Striem is already open; close it first, or drop the files on its window")
	}
	if err != nil {
		return nil, err
	}
	server := api.New(logger, web.Dist())
	// The budget stops players copying a server's data out; here the data
	// is the user's own.
	server.SetResultBudget(0)
	w := &workspace{logger: logger, server: server, dataDir: dataDir, lock: lock}
	w.closing, w.close = context.WithCancel(context.Background())
	return w, nil
}

// Open replaces the open files with datasets and returns what was loaded.
// If it fails, those that were open stay so. The segments it no longer needs
// stay too, for the caller to remove.
func (w *workspace) Open(ctx context.Context, name string, datasets []deploy.Dataset, progressed func(deploy.Progress), leftOut func(dataset, where string, n int, reason error)) (*deploy.Deployment, error) {
	w.opening.Lock()
	defer w.opening.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(w.closing, cancel)()
	maxInput, err := ingest.MaxInputBytesFromEnv()
	if err != nil {
		return nil, err
	}
	d, err := deploy.LoadFiles(ctx, name, datasets, deploy.Options{
		DataDir: w.dataDir, MaxInputBytes: maxInput, Logger: w.logger, Locked: true, KeepUnused: true, SchemaOnly: true,
		Progress: progressed, LeftOut: leftOut,
	})
	if err != nil {
		return nil, err
	}
	out := &api.Deployment{ChallengeName: name, Catalog: d.Catalog, Workers: worker.DefaultWorkers(queryMemory, runtime.GOMAXPROCS(0))}
	for _, dataset := range d.Datasets {
		out.Invalid += dataset.Invalid
		out.Skipped += dataset.Skipped
	}
	if out.Progress, err = progress.Open(filepath.Join(w.dataDir, "progress.json"), progress.Challenge{}); err != nil {
		return nil, err
	}
	command, err := worker.Command()
	if err != nil {
		return nil, err
	}
	// The pool outlives the request that opened the files.
	pool, err := worker.New(context.Background(), worker.Options{
		Workers: out.Workers, Memory: queryMemory, Segments: d.Segments, Command: command, Logger: w.logger,
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		pool.Close()
		return nil, err
	}
	old := w.queries
	w.queries, w.used = newQueries(pool), d.Segments
	out.Queries = w.queries
	w.server.SetDeployment(out)
	if old != nil {
		old.Close()
	}
	return d, nil
}

// Shut closes the open files. The server keeps the last deployment, whose
// queries are refused from now on.
func (w *workspace) Shut() {
	w.opening.Lock()
	defer w.opening.Unlock()
	if w.queries != nil {
		w.queries.Close()
		w.queries, w.used = nil, nil
	}
}

// Prune removes the stored columns that are neither open nor among keep.
func (w *workspace) Prune(keep []deploy.Segment) {
	w.opening.Lock()
	defer w.opening.Unlock()
	deploy.RemoveUnused(w.dataDir, append(keep, w.used...), w.logger)
}

// Stored is the space the stored columns named segment take, if there are any.
func (w *workspace) Stored(segment string) int64 {
	if segment == "" {
		return 0
	}
	return sizeOf(filepath.Join(w.dataDir, "segments", segment))
}

// StoredAll is the space all stored columns take.
func (w *workspace) StoredAll() int64 { return sizeOf(filepath.Join(w.dataDir, "segments")) }

func sizeOf(dir string) int64 {
	var size int64
	filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if info, err := entry.Info(); err == nil {
			size += info.Size()
		}
		return nil
	})
	return size
}

// Close ends the query workers and releases the data directory.
func (w *workspace) Close() {
	w.close()
	w.opening.Lock()
	defer w.opening.Unlock()
	if w.queries != nil {
		w.queries.pool.Close()
	}
	// An export that was under way removes its unfinished file.
	w.exporting.Lock()
	defer w.exporting.Unlock()
	w.lock.Close()
}

// queries runs queries on a pool that can be closed once they are done.
type queries struct {
	mu     sync.RWMutex // held for reading by each query
	pool   *worker.Pool
	closed bool
	// ending ends exports, which would hold up Close for long.
	ending context.Context
	end    context.CancelFunc
}

func (q *queries) Run(ctx context.Context, request query.Request) query.Response {
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.closed {
		return query.Fail(query.Canceled)
	}
	if request.Export != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(q.ending, cancel)()
	}
	return q.pool.Run(ctx, request)
}

func newQueries(pool *worker.Pool) *queries {
	q := &queries{pool: pool}
	q.ending, q.end = context.WithCancel(context.Background())
	return q
}

// Close ends exports, waits for the other running queries, which have a short
// time limit, and ends the workers.
func (q *queries) Close() {
	q.end()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.pool.Close()
}

// explain puts an import error in the words of the import dialog instead of
// the manifest's.
func explain(err error) string {
	text := err.Error()
	var failed *deploy.ImportError
	var record *ingest.InvalidRecord
	switch {
	case errors.Is(err, context.Canceled):
		return "The import was cancelled."
	case errors.As(err, &record):
		text = record.Where + ": " + record.Reason.Error()
		if errors.As(err, &failed) {
			text = failed.Dataset + ", " + text
		}
	case errors.As(err, &failed):
		text = failed.Dataset + ": " + failed.Err.Error()
	}
	return strings.NewReplacer(
		"set timestampYear on the dataset", "set the year of the first record",
		"or set format on the dataset", "or choose its format",
		"timezone and timestampYear need a timestampFormat layout", "a time zone or year needs a time format",
		"dataset ", "",
	).Replace(text)
}
