package main

import (
	"context"
	"embed"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/kawijayaa/striem/internal/api"
	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/ingest"
	"github.com/kawijayaa/striem/internal/progress"
	"github.com/kawijayaa/striem/internal/worker"
	"github.com/kawijayaa/striem/web"
	"github.com/wailsapp/wails/v3/pkg/application"
)

// queryMemory is what the query workers' heaps may take together.
const queryMemory = 2 << 30

//go:embed sample
var sample embed.FS

// workspace is a loaded deployment and the server that answers for it.
type workspace struct {
	server     *api.Server
	deployment *deploy.Deployment
	pool       *worker.Pool
}

func defaultDataDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(cache, "striem-desktop"), nil
}

// openSample opens the built-in sample. Opening the user's own files needs
// a loader without a manifest, which comes next.
func openSample(dataDir string, logger *slog.Logger) (*workspace, error) {
	source := filepath.Join(dataDir, "sample")
	if err := os.MkdirAll(source, 0o750); err != nil {
		return nil, err
	}
	entries, err := fs.ReadDir(sample, "sample")
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		data, err := sample.ReadFile("sample/" + entry.Name())
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(source, entry.Name()), data, 0o640); err != nil {
			return nil, err
		}
	}
	return openManifest(filepath.Join(source, "manifest.yaml"), filepath.Join(dataDir, "sample-data"), logger)
}

func openManifest(manifest, dataDir string, logger *slog.Logger) (w *workspace, err error) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return nil, err
	}
	maxInput, err := ingest.MaxInputBytesFromEnv()
	if err != nil {
		return nil, err
	}
	d, err := deploy.Load(context.Background(), manifest, deploy.Options{DataDir: dataDir, MaxInputBytes: maxInput, Logger: logger})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			d.Close()
		}
	}()
	out := &api.Deployment{ChallengeName: d.Manifest.ChallengeName, Catalog: d.Catalog}
	for _, dataset := range d.Datasets {
		out.Invalid += dataset.Invalid
		out.Skipped += dataset.Skipped
	}
	challenge, err := d.Manifest.Challenge()
	if err != nil {
		return nil, err
	}
	if out.Progress, err = progress.Open(filepath.Join(dataDir, "progress.json"), challenge); err != nil {
		return nil, err
	}
	command, err := worker.Command()
	if err != nil {
		return nil, err
	}
	out.Workers = worker.DefaultWorkers(queryMemory, runtime.GOMAXPROCS(0))
	pool, err := worker.New(context.Background(), worker.Options{
		Workers: out.Workers, Memory: queryMemory, Segments: d.Segments, Command: command, Logger: logger,
	})
	if err != nil {
		return nil, err
	}
	out.Queries = pool
	server := api.New(logger, web.Dist())
	// The budget stops players copying a server's data out; here the data
	// is the user's own.
	server.SetResultBudget(0)
	server.SetDeployment(out)
	return &workspace{server: server, deployment: d, pool: pool}, nil
}

// Close ends the query workers and releases the data directory.
func (w *workspace) Close() {
	w.pool.Close()
	w.deployment.Close()
}

// Handler sends every request to the API server except those of Wails' own
// runtime. As middleware it sees requests before Wails can replace a
// response, such as an index page, with its own.
func (w *workspace) Handler() application.Middleware {
	handler := w.server.Handler()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/wails/") {
				next.ServeHTTP(rw, r)
				return
			}
			handler.ServeHTTP(rw, r)
		})
	}
}
