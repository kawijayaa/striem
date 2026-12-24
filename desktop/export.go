package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/kawijayaa/striem/internal/engine"
	"github.com/kawijayaa/striem/internal/query"
	"github.com/kawijayaa/striem/internal/value"
)

// exportRequest is a query whose result to save.
type exportRequest struct {
	Query     string `json:"query"`
	TimeRange *struct {
		Start time.Time `json:"start"`
		End   time.Time `json:"end"`
	} `json:"timeRange"`
	// At is when the query ran, so that now() and ago() mean the same.
	At     time.Time `json:"at"`
	Format string    `json:"format"`
}

type exported struct {
	Name string `json:"name"`
	Rows int    `json:"rows"`
}

// export asks where to save the request's whole result and writes it there.
// It returns nil if the user chose no file.
func (d *desktop) export(ctx context.Context, request exportRequest) (*exported, error) {
	if request.Format != "csv" && request.Format != "json" {
		return nil, errors.New("choose CSV or JSON")
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.mu.Lock()
	if d.cancelExport != nil {
		d.mu.Unlock()
		return nil, errors.New("another export is under way")
	}
	d.cancelExport = cancel
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.cancelExport = nil
		d.mu.Unlock()
	}()
	path, err := d.save("results." + request.Format)
	if err != nil || path == "" {
		return nil, err
	}
	if d.isLog(path) {
		return nil, fmt.Errorf("%s is one of your log files; choose another name", filepath.Base(path))
	}
	run := query.Request{Query: request.Query, Now: request.At}
	if r := request.TimeRange; r != nil {
		run.TimeRange = &engine.TimeRange{Start: value.FromTime(r.Start), End: value.FromTime(r.End)}
	}
	rows, err := d.workspace.Export(ctx, run, path, request.Format)
	if err != nil {
		return nil, err
	}
	return &exported{filepath.Base(path), rows}, nil
}

// isLog says whether path is a file that is open or remembered, which
// nothing here may change.
func (d *desktop) isLog(path string) bool {
	target, err := os.Stat(path)
	if err != nil {
		return false
	}
	d.mu.Lock()
	var paths []string
	for _, f := range d.files {
		paths = append(paths, f.path)
	}
	d.mu.Unlock()
	for _, w := range d.library.All() {
		for _, f := range w.Files {
			paths = append(paths, f.Path)
		}
	}
	for _, p := range paths {
		if log, err := os.Stat(p); err == nil && os.SameFile(target, log) {
			return true
		}
	}
	return false
}

// Export writes the whole result of request to path. What was there stays
// until the result is complete.
func (w *workspace) Export(ctx context.Context, request query.Request, path, format string) (int, error) {
	w.exporting.Lock()
	defer w.exporting.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(w.closing, cancel)()
	w.opening.Lock()
	queries := w.queries
	w.opening.Unlock()
	if queries == nil || w.closing.Err() != nil {
		return 0, errors.New("no files are open")
	}
	// Replacing a link would leave the file it names as it was.
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	partial := filepath.Join(filepath.Dir(path), ".striem-"+rand.Text()+".part")
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o666)
	if err != nil {
		return 0, fmt.Errorf("cannot save there: %w", errors.Unwrap(err))
	}
	file.Close()
	defer removeSoon(partial)
	request.Export = &query.Export{Path: partial, Format: format}
	response := queries.Run(ctx, request)
	switch response.Outcome {
	case query.OK:
	case query.Canceled:
		return 0, errors.New("The export was cancelled.")
	case query.Timeout:
		return 0, fmt.Errorf("the export took longer than %d minutes; narrow the query", int(query.ExportTimeLimit.Minutes()))
	default:
		return 0, errors.New(response.Message)
	}
	return response.Rows, os.Rename(partial, path)
}

// removeSoon deletes path, if it is there. Windows refuses while a worker has
// it open, and one that was just ended takes a moment to let go.
func removeSoon(path string) {
	for range 100 {
		if err := os.Remove(path); err == nil || errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}
