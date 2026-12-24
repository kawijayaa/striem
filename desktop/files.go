package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/kawijayaa/striem/internal/deploy"
	"github.com/kawijayaa/striem/internal/ingest"
	"github.com/kawijayaa/striem/internal/value"
	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	// maxFiles bounds the files waiting to be opened.
	maxFiles = 50
	// previewRecords and previewColumns bound a preview.
	previewRecords = 8
	previewColumns = 40
	maxCell        = 200
)

// desktop is the application behind the window: the workspace, and the
// files chosen to be opened next. The page knows those by number, and only
// the user's choices add to them, so it cannot name files of its own.
type desktop struct {
	workspace *workspace
	// pick asks the user for files.
	pick func() ([]string, error)
	// arrived tells the page that files were added.
	arrived func()

	mu    sync.Mutex
	next  int
	files []*chosenFile
}

type chosenFile struct {
	id    int
	path  string
	guess sync.Once
	// suggested is how to read the file, and note what to check about it.
	suggested deploy.Dataset
	note      string
}

// Add puts files among those to open next.
func (d *desktop) Add(paths []string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, path := range paths {
		path, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if slices.ContainsFunc(d.files, func(f *chosenFile) bool { return f.path == path }) {
			continue
		}
		if len(d.files) >= maxFiles {
			return fmt.Errorf("at most %d files can be opened together", maxFiles)
		}
		d.next++
		d.files = append(d.files, &chosenFile{id: d.next, path: path})
	}
	return nil
}

func (d *desktop) file(id int) *chosenFile {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, f := range d.files {
		if f.id == id {
			return f
		}
	}
	return nil
}

// settings are what the import dialog can change about a file.
type settings struct {
	Table              string `json:"table"`
	Format             string `json:"format"`
	TimestampPath      string `json:"timestampPath"`
	TimestampFormat    string `json:"timestampFormat"`
	Timezone           string `json:"timezone"`
	TimestampYear      int    `json:"timestampYear"`
	Pattern            string `json:"pattern"`
	Delimiter          string `json:"delimiter"`
	RecordsPath        string `json:"recordsPath"`
	SkipInvalidTimes   bool   `json:"skipInvalidTimes"`
	SkipInvalidRecords bool   `json:"skipInvalidRecords"`
}

func settingsOf(d deploy.Dataset) settings {
	return settings{
		Table: d.Table, Format: d.Format, TimestampPath: d.TimestampPath, TimestampFormat: d.TimestampFormat,
		Timezone: d.Timezone, TimestampYear: d.TimestampYear, Pattern: d.Pattern, Delimiter: d.Delimiter, RecordsPath: d.RecordsPath,
	}
}

func (s settings) dataset(path string) deploy.Dataset {
	policy := func(skip bool) string {
		if skip {
			return "skip"
		}
		return "fail"
	}
	d := deploy.Dataset{
		Name: filepath.Base(path), Path: path, Table: strings.TrimSpace(s.Table), Format: s.Format,
		TimestampPath: strings.TrimSpace(s.TimestampPath), TimestampFormat: strings.TrimSpace(s.TimestampFormat),
		Timezone: strings.TrimSpace(s.Timezone), TimestampYear: s.TimestampYear,
		InvalidTimestamps: policy(s.SkipInvalidTimes), InvalidRecords: policy(s.SkipInvalidRecords),
	}
	// Settings of another format may be left over from before it changed.
	switch s.Format {
	case ingest.FormatText:
		d.Pattern = s.Pattern
	case ingest.FormatCSV:
		d.Delimiter = s.Delimiter
	case ingest.FormatJSON:
		d.RecordsPath = strings.TrimSpace(s.RecordsPath)
	}
	return d
}

// preview is a file as it would be imported.
type preview struct {
	ID       int      `json:"id"`
	Name     string   `json:"name"`
	Path     string   `json:"path"`
	Size     int64    `json:"size"`
	Settings settings `json:"settings"`
	Note     string   `json:"note,omitempty"`
	Error    string   `json:"error,omitempty"`
	// Fields are the paths that could hold the time.
	Fields  []string   `json:"fields"`
	Columns []string   `json:"columns"`
	Rows    [][]string `json:"rows"`
	// Times are the rows' times, empty where unreadable, and TimeError
	// says why the first of those is.
	Times     []string `json:"times"`
	TimeError string   `json:"timeError,omitempty"`
}

// preview reads the start of a file by s, or as suggested without it.
func (d *desktop) preview(ctx context.Context, f *chosenFile, s *settings) preview {
	out := preview{ID: f.id, Name: filepath.Base(f.path), Path: f.path, Fields: []string{}, Columns: []string{}, Rows: [][]string{}, Times: []string{}}
	info, err := os.Stat(f.path)
	switch {
	case err != nil:
		out.Error = err.Error()
	case info.IsDir():
		out.Error = "This is a folder. Choose the files in it instead."
	case !info.Mode().IsRegular():
		out.Error = "This is not a regular file."
	}
	if out.Error != "" {
		return out
	}
	out.Size = info.Size()
	if s == nil {
		// Not the request's context: the guess is kept.
		f.guess.Do(func() { f.suggested, f.note = guess(context.WithoutCancel(ctx), f.path) })
		suggested := settingsOf(f.suggested)
		s, out.Note = &suggested, f.note
	}
	out.Settings = *s
	dataset := s.dataset(f.path)
	if !deploy.ValidTableName(dataset.Table) {
		out.Error = tableRule
	}
	sampled, mapping, err := deploy.Sample(ctx, dataset, guessRecords, 0)
	if err != nil {
		out.Error = explain(err)
	} else if len(sampled.Records) == 0 {
		out.Error = "No records found."
	}
	for _, field := range fieldPaths(sampled.Records) {
		out.Fields = append(out.Fields, field.path)
	}
	if mapping.TimestampPath != "" {
		times, failed := ingest.Times(sampled.Records, mapping)
		for i := range times {
			text := ""
			if failed[i] == nil {
				text = value.FormatDatetime(times[i])
			} else if out.TimeError == "" {
				out.TimeError = fmt.Sprintf("Record %d: %s", i+1, explain(failed[i]))
			}
			if i < previewRecords {
				out.Times = append(out.Times, text)
			}
		}
	}
	shown := sampled.Records[:min(len(sampled.Records), previewRecords)]
	for _, record := range shown {
		for _, name := range record.Names {
			if len(out.Columns) < previewColumns && !slices.Contains(out.Columns, name) {
				out.Columns = append(out.Columns, name)
			}
		}
	}
	for _, record := range shown {
		row := make([]string, len(out.Columns))
		for i, name := range out.Columns {
			row[i] = cell(value.ToString(record.Values[name]))
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

const tableRule = "A table name has letters, digits and _, does not start with a digit, and is not Events, which holds every table."

func cell(text string) string {
	if len(text) <= maxCell {
		return text
	}
	n := maxCell
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n] + "…"
}

// open opens the chosen files as they are set and forgets them.
func (d *desktop) open(ctx context.Context, chosen []openFile) error {
	if len(chosen) == 0 {
		return errors.New("no files are chosen")
	}
	datasets := make([]deploy.Dataset, len(chosen))
	names, tables := map[string]int{}, map[string]string{}
	for i, c := range chosen {
		f := d.file(c.ID)
		if f == nil {
			return errors.New("a chosen file is no longer known; choose it again")
		}
		dataset := c.Settings.dataset(f.path)
		if !deploy.ValidTableName(dataset.Table) {
			return fmt.Errorf("%s: %s", dataset.Name, tableRule)
		}
		// Tables that differ only in case are one, as the manifest rules.
		key := strings.ToLower(dataset.Table)
		if spelling, ok := tables[key]; ok {
			dataset.Table = spelling
		}
		tables[key] = dataset.Table
		base := dataset.Name
		for names[dataset.Name] > 0 {
			names[base]++
			dataset.Name = fmt.Sprintf("%s (%d)", base, names[base])
		}
		names[dataset.Name]++
		datasets[i] = dataset
	}
	if err := d.workspace.Open(ctx, datasets); err != nil {
		return errors.New(explain(err))
	}
	d.dismiss()
	return nil
}

func (d *desktop) dismiss() {
	d.mu.Lock()
	d.files = nil
	d.mu.Unlock()
}

type openFile struct {
	ID       int      `json:"id"`
	Settings settings `json:"settings"`
}

// Handler serves the interface: the application's own API under
// /api/desktop/, the API server for the rest, and Wails' runtime. As
// middleware it sees requests before Wails can replace a response, such as
// an index page, with its own.
func (d *desktop) Handler() application.Middleware {
	own := http.NewServeMux()
	own.HandleFunc("GET /api/ready", func(w http.ResponseWriter, r *http.Request) {
		name := d.workspace.Name()
		status := "ok"
		if name == "" {
			status = "empty"
		}
		reply(w, http.StatusOK, map[string]any{"status": status, "challengeName": name, "desktop": true})
	})
	own.HandleFunc("GET /api/desktop/files", func(w http.ResponseWriter, r *http.Request) {
		reply(w, http.StatusOK, d.previews(r.Context()))
	})
	own.HandleFunc("POST /api/desktop/pick", func(w http.ResponseWriter, r *http.Request) {
		paths, err := d.pick()
		if err == nil {
			err = d.Add(paths)
		}
		if err != nil {
			refuse(w, err)
			return
		}
		reply(w, http.StatusOK, d.previews(r.Context()))
	})
	own.HandleFunc("POST /api/desktop/preview", func(w http.ResponseWriter, r *http.Request) {
		var request openFile
		if !read(w, r, &request) {
			return
		}
		f := d.file(request.ID)
		if f == nil {
			refuse(w, errors.New("the file is no longer known; choose it again"))
			return
		}
		reply(w, http.StatusOK, d.preview(r.Context(), f, &request.Settings))
	})
	own.HandleFunc("POST /api/desktop/open", func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Files []openFile `json:"files"`
		}
		if !read(w, r, &request) {
			return
		}
		if err := d.open(r.Context(), request.Files); err != nil {
			refuse(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	own.HandleFunc("POST /api/desktop/dismiss", func(w http.ResponseWriter, r *http.Request) {
		d.dismiss()
		w.WriteHeader(http.StatusNoContent)
	})
	workspace := d.workspace.server.Handler()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasPrefix(r.URL.Path, "/wails/"):
				next.ServeHTTP(w, r)
			case r.URL.Path == "/api/ready" || strings.HasPrefix(r.URL.Path, "/api/desktop/"):
				w.Header().Set("Cache-Control", "no-store")
				// As the API server asks of requests that do something.
				if r.Method != http.MethodGet && r.Header.Get("X-Striem-Request") != "1" {
					reply(w, http.StatusForbidden, map[string]string{"error": "request could not be verified"})
					return
				}
				own.ServeHTTP(w, r)
			default:
				workspace.ServeHTTP(w, r)
			}
		})
	}
}

// previews previews the files to open, several at once.
func (d *desktop) previews(ctx context.Context) []preview {
	d.mu.Lock()
	files := slices.Clone(d.files)
	d.mu.Unlock()
	out := make([]preview, len(files))
	var wg sync.WaitGroup
	slots := make(chan struct{}, 4)
	for i, f := range files {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			out[i] = d.preview(ctx, f, nil)
		})
	}
	wg.Wait()
	return out
}

func read(w http.ResponseWriter, r *http.Request, into any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(into); err != nil {
		reply(w, http.StatusBadRequest, map[string]string{"error": "request is not valid: " + err.Error()})
		return false
	}
	return true
}

func refuse(w http.ResponseWriter, err error) {
	reply(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error()})
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
