package main

import (
	"context"
	"errors"
	"fmt"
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
	queries *queries
	mu      sync.Mutex
	name    string // empty until files are open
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

// Name is what the open files are called, or nothing if none are open.
func (w *workspace) Name() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.name
}

// Open replaces the open files with datasets. If it fails, those that were
// open stay so.
func (w *workspace) Open(ctx context.Context, datasets []deploy.Dataset) (err error) {
	w.opening.Lock()
	defer w.opening.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(w.closing, cancel)()
	maxInput, err := ingest.MaxInputBytesFromEnv()
	if err != nil {
		return err
	}
	name := workspaceName(datasets)
	d, err := deploy.LoadFiles(ctx, name, datasets, deploy.Options{
		DataDir: w.dataDir, MaxInputBytes: maxInput, Logger: w.logger, Locked: true, KeepUnused: true,
	})
	if err != nil {
		return err
	}
	out := &api.Deployment{ChallengeName: name, Catalog: d.Catalog, Workers: worker.DefaultWorkers(queryMemory, runtime.GOMAXPROCS(0))}
	for _, dataset := range d.Datasets {
		out.Invalid += dataset.Invalid
		out.Skipped += dataset.Skipped
	}
	if out.Progress, err = progress.Open(filepath.Join(w.dataDir, "progress.json"), progress.Challenge{}); err != nil {
		return err
	}
	command, err := worker.Command()
	if err != nil {
		return err
	}
	// The pool outlives the request that opened the files.
	pool, err := worker.New(context.Background(), worker.Options{
		Workers: out.Workers, Memory: queryMemory, Segments: d.Segments, Command: command, Logger: w.logger,
	})
	if err != nil {
		return err
	}
	old := w.queries
	w.queries = &queries{pool: pool}
	out.Queries = w.queries
	w.server.SetDeployment(out)
	w.mu.Lock()
	w.name = name
	w.mu.Unlock()
	if old != nil {
		old.Close()
	}
	deploy.RemoveUnused(w.dataDir, d.Segments, w.logger)
	return nil
}

// workspaceName names the open files. Saved queries belong to the name.
func workspaceName(datasets []deploy.Dataset) string {
	name := []rune(datasets[0].Name)
	if len(name) > 80 {
		name = append(name[:79], '…')
	}
	if n := len(datasets) - 1; n > 0 {
		return fmt.Sprintf("%s and %d more", string(name), n)
	}
	return string(name)
}

// Close ends the query workers and releases the data directory.
func (w *workspace) Close() {
	w.close()
	w.opening.Lock()
	defer w.opening.Unlock()
	if w.queries != nil {
		w.queries.pool.Close()
	}
	w.lock.Close()
}

// queries runs queries on a pool that can be closed once they are done.
type queries struct {
	mu     sync.RWMutex // held for reading by each query
	pool   *worker.Pool
	closed bool
}

func (q *queries) Run(ctx context.Context, request query.Request) query.Response {
	q.mu.RLock()
	defer q.mu.RUnlock()
	if q.closed {
		return query.Fail(query.Canceled)
	}
	return q.pool.Run(ctx, request)
}

// Close waits for the running queries, which have a time limit, and ends
// the workers.
func (q *queries) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.pool.Close()
}

// explain puts an import error in the words of the import dialog instead of
// the manifest's.
func explain(err error) string {
	return strings.NewReplacer(
		"; repair the file, or set invalidRecords: skip on the dataset to leave such records out", ". Tick “Leave out unreadable records” to import the rest",
		"set timestampYear on the dataset", "set the year of the first record",
		"or set format on the dataset", "or choose its format",
		"timezone and timestampYear need a timestampFormat layout", "a time zone or year needs a time format",
		"import dataset ", "", "dataset ", "",
	).Replace(err.Error())
}
