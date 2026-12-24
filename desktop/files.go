package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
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

// desktop is the application behind the window: the workspace, its files and
// those chosen to be opened next. The page knows them by number, and only
// the user's choices add to them, so it cannot name files of its own.
type desktop struct {
	workspace *workspace
	library   *library
	// pick asks the user for files.
	pick func() ([]string, error)
	// save asks where to save a file, suggesting a name.
	save func(name string) (string, error)
	// arrived tells the page that files were added.
	arrived func()

	mu    sync.Mutex
	next  int
	files []*chosenFile
	// id and name are the open workspace's, or empty. It may have no files,
	// or none that are imported.
	id, name string
	leftOut  int
	// importing is how far an import has come, and cancel ends it.
	importing deploy.Progress
	cancel    context.CancelFunc
	// cancelExport ends an export, if one is under way.
	cancelExport context.CancelFunc
}

type chosenFile struct {
	id    int
	path  string
	guess sync.Once
	// suggested is how to read the file, and note what to check about it.
	suggested deploy.Dataset
	note      string
	// set is how the file was read when it was last open, if it was, and
	// open says that it is now.
	set  *settings
	open bool
	// saved says that the file belongs to the workspace, and idle that it is
	// not to be imported. Choosing an idle file again wakes it.
	saved, idle, woken bool
	segment            string
	imported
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
		if i := slices.IndexFunc(d.files, func(f *chosenFile) bool { return f.path == path }); i >= 0 {
			// A new number brings it back if the dialog took it off its list.
			d.next++
			f := d.files[i]
			f.id = d.next
			if f.idle {
				f.idle, f.woken = false, true
			}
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
	// Open says that the file is open, with what was imported of it.
	Open bool `json:"open"`
	// Saved says that it belongs to the workspace, Idle that it does but is
	// not imported, and Fresh that it waits for the user to open it.
	Saved bool `json:"saved"`
	Idle  bool `json:"idle"`
	Fresh bool `json:"fresh"`
	// Stored is the space the imported copy takes.
	Stored   int64    `json:"stored"`
	Imported imported `json:"imported"`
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
	out := preview{ID: f.id, Name: filepath.Base(f.path), Path: f.path, Fields: []string{}, Columns: []string{}, Rows: [][]string{}, Times: []string{}, Open: f.open, Imported: f.imported,
		Saved: f.saved, Idle: f.idle, Fresh: !f.saved || f.woken, Stored: d.workspace.Stored(f.segment)}
	info, err := os.Stat(f.path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		out.Error = missing(f.path)
	case err != nil:
		out.Error = err.Error()
	case info.IsDir():
		out.Error = "This is a folder. Choose the files in it instead."
	case !info.Mode().IsRegular():
		out.Error = "This is not a regular file."
	}
	if out.Error != "" {
		if f.set != nil {
			out.Settings = *f.set
		}
		return out
	}
	out.Size = info.Size()
	if s == nil {
		s = f.set
	}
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

func missing(path string) string {
	return filepath.Base(path) + " is no longer in " + filepath.Dir(path) + "."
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

// refusal is an import that failed.
type refusal struct {
	Error string `json:"error"`
	// File is the file it failed at, if one, and Skip the setting that
	// would leave out what it failed over: "records" or "times".
	File int    `json:"file,omitempty"`
	Skip string `json:"skip,omitempty"`
}

// openChosen makes the chosen files those of the workspace and opens the ones
// that are not idle, set as they are. Without an open workspace it makes one
// called name. A file that is open already with the same settings comes from
// the store.
func (d *desktop) openChosen(ctx context.Context, name string, chosen []openFile) *refusal {
	if len(chosen) == 0 {
		return &refusal{Error: "No files are chosen."}
	}
	files := make([]*chosenFile, len(chosen))
	paths := make([]string, len(chosen))
	var datasets []deploy.Dataset
	var active []int // the index in chosen of each dataset
	names, tables := map[string]int{}, map[string]string{}
	for i, c := range chosen {
		f := d.file(c.ID)
		if f == nil {
			return &refusal{Error: "A chosen file is no longer known. Choose it again."}
		}
		files[i], paths[i] = f, f.path
		if c.Idle {
			continue
		}
		if _, err := os.Stat(f.path); errors.Is(err, fs.ErrNotExist) {
			return &refusal{Error: missing(f.path) + " Put it back, or remove the file here.", File: f.id}
		}
		dataset := c.Settings.dataset(f.path)
		if !deploy.ValidTableName(dataset.Table) {
			return &refusal{Error: dataset.Name + ": " + tableRule, File: f.id}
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
		datasets, active = append(datasets, dataset), append(active, i)
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	d.mu.Lock()
	if d.cancel != nil {
		d.mu.Unlock()
		return &refusal{Error: "Files are being imported already."}
	}
	d.cancel, d.importing = cancel, deploy.Progress{}
	id := d.id
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.cancel = nil
		d.mu.Unlock()
	}()

	w, err := d.target(id, name, paths)
	if err != nil {
		return &refusal{Error: err.Error()}
	}
	w.Opened, w.Files = time.Now().UTC(), make([]savedFile, len(chosen))
	for i, c := range chosen {
		w.Files[i] = savedFile{Path: paths[i], Settings: c.Settings}
	}
	leftOut := 0
	if len(datasets) == 0 {
		d.workspace.Shut()
	} else {
		problems := map[string][]string{}
		loaded, err := d.workspace.Open(ctx, w.Name, datasets, func(p deploy.Progress) {
			d.mu.Lock()
			d.importing = p
			d.mu.Unlock()
		}, func(dataset, where string, n int, reason error) {
			if len(problems[dataset]) < maxProblems {
				problems[dataset] = append(problems[dataset], where+": "+explain(reason))
			}
		})
		if err != nil {
			opened := make([]*chosenFile, len(active))
			for k, i := range active {
				opened[k] = files[i]
			}
			return d.refuse(err, datasets, opened)
		}
		for k, info := range loaded.Datasets {
			segment := filepath.Base(loaded.Segments[k].Dir)
			result := imported{Rows: info.Rows, LeftOut: info.Skipped + info.Invalid, Problems: problems[info.Name]}
			if result.LeftOut > 0 && result.Problems == nil {
				result.Problems = d.library.Problems(segment)
			}
			leftOut += result.LeftOut
			w.Files[active[k]].Segment, w.Files[active[k]].imported = segment, result
		}
	}
	saveErr := d.library.Put(w)
	if saveErr == nil {
		d.workspace.Prune(d.library.Segments())
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.id, d.name, d.leftOut = w.ID, w.Name, leftOut
	d.list(w, true)
	if saveErr != nil {
		return &refusal{Error: "The files are open, but the workspace could not be saved: " + saveErr.Error()}
	}
	return nil
}

// target is the workspace to open files in: the open one, or a new one. One
// without a name is that which was made for these very files, if there is
// one, so opening a log twice does not make two.
func (d *desktop) target(id, name string, paths []string) (savedWorkspace, error) {
	if id == "" && strings.TrimSpace(name) == "" {
		id = d.library.IDFor(paths)
	}
	if id != "" {
		w, ok := d.library.Get(id)
		if !ok {
			return w, errNoWorkspace
		}
		return w, nil
	}
	if strings.TrimSpace(name) == "" {
		return savedWorkspace{ID: rand.Text(), Name: d.library.freeName(filepath.Base(paths[0]))}, nil
	}
	name, err := d.library.checkName(name, "")
	return savedWorkspace{ID: rand.Text(), Name: name}, err
}

// list makes the files of w those of the application. d.mu is held.
func (d *desktop) list(w savedWorkspace, open bool) {
	d.files = nil
	for _, f := range w.Files {
		d.next++
		idle := f.Segment == ""
		d.files = append(d.files, &chosenFile{
			id: d.next, path: f.Path, set: &f.Settings, open: open && !idle, saved: true, idle: idle, segment: f.Segment, imported: f.imported,
		})
	}
}

// refuse explains a failed import and what would let it pass.
func (d *desktop) refuse(err error, datasets []deploy.Dataset, files []*chosenFile) *refusal {
	out := &refusal{Error: explain(err)}
	var failed *deploy.ImportError
	if errors.As(err, &failed) {
		if i := slices.IndexFunc(datasets, func(x deploy.Dataset) bool { return x.Name == failed.Dataset }); i >= 0 {
			out.File = files[i].id
		}
	}
	var record *ingest.InvalidRecord
	if errors.As(err, &record) {
		out.Skip = "records"
		if record.Time {
			out.Skip = "times"
		}
	}
	return out
}

// away returns an error if the workspace id is open, or files are being
// imported, which may be into it.
func (d *desktop) away(id string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case d.cancel != nil:
		return errImporting
	case d.id == id:
		return errors.New("the workspace is open; close it first")
	}
	return nil
}

// remove deletes a workspace and what is stored of it, but not its logs.
func (d *desktop) remove(id string) error {
	if err := d.away(id); err != nil {
		return err
	}
	if err := d.library.Delete(id); err != nil {
		return err
	}
	d.workspace.Prune(d.library.Segments())
	return nil
}

// free deletes the imported copies of a workspace's files and returns the
// space that gave back. Copies another workspace uses stay.
func (d *desktop) free(id string) (int64, error) {
	if err := d.away(id); err != nil {
		return 0, err
	}
	before := d.workspace.StoredAll()
	if err := d.library.Free(id); err != nil {
		return 0, err
	}
	d.workspace.Prune(d.library.Segments())
	return before - d.workspace.StoredAll(), nil
}

// dismiss forgets the files that were chosen but not opened.
func (d *desktop) dismiss() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.files = slices.DeleteFunc(d.files, func(f *chosenFile) bool { return !f.saved })
	for _, f := range d.files {
		if f.woken {
			f.idle, f.woken = true, false
		}
	}
}

// shut closes the open workspace.
func (d *desktop) shut() error {
	d.mu.Lock()
	busy := d.cancel != nil
	d.mu.Unlock()
	if busy {
		return errImporting
	}
	d.workspace.Shut()
	d.mu.Lock()
	defer d.mu.Unlock()
	d.files, d.id, d.name, d.leftOut = nil, "", "", 0
	return nil
}

var errImporting = errors.New("files are being imported; cancel that first")

// enter closes the open workspace and goes to another, whose files are then
// to be opened as they were.
func (d *desktop) enter(id string) error {
	w, ok := d.library.Get(id)
	if !ok {
		return errNoWorkspace
	}
	if err := d.shut(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.id, d.name = w.ID, w.Name
	d.list(w, false)
	return nil
}

type openFile struct {
	ID       int      `json:"id"`
	Settings settings `json:"settings"`
	// Idle keeps the file in the workspace without importing it.
	Idle bool `json:"idle"`
}

// Handler serves the interface: the application's own API under
// /api/desktop/, the API server for the rest, and Wails' runtime. As
// middleware it sees requests before Wails can replace a response, such as
// an index page, with its own.
func (d *desktop) Handler() application.Middleware {
	own := http.NewServeMux()
	own.HandleFunc("GET /api/ready", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		status := "empty"
		if slices.ContainsFunc(d.files, func(f *chosenFile) bool { return f.open }) {
			status = "ok"
		}
		reply(w, http.StatusOK, map[string]any{
			"status": status, "challengeName": d.name,
			"desktop": map[string]any{"workspace": d.id, "name": d.name, "files": len(d.files), "leftOut": d.leftOut},
		})
	})
	own.HandleFunc("GET /api/desktop/workspaces", func(w http.ResponseWriter, r *http.Request) {
		type item struct {
			ID     string    `json:"id"`
			Name   string    `json:"name"`
			Opened time.Time `json:"opened"`
			Paths  []string  `json:"paths"`
			// Stored is the space its imported copies take.
			Stored int64 `json:"stored"`
		}
		list := []item{}
		for _, w := range d.library.All() {
			i := item{w.ID, w.Name, w.Opened, []string{}, 0}
			seen := map[string]bool{"": true}
			for _, f := range w.Files {
				i.Paths = append(i.Paths, f.Path)
				if !seen[f.Segment] {
					seen[f.Segment] = true
					i.Stored += d.workspace.Stored(f.Segment)
				}
			}
			list = append(list, i)
		}
		// Workspaces can share copies, so the total is not their sum.
		reply(w, http.StatusOK, map[string]any{"workspaces": list, "stored": d.workspace.StoredAll()})
	})
	own.HandleFunc("GET /api/desktop/progress", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		reply(w, http.StatusOK, d.importing)
	})
	own.HandleFunc("POST /api/desktop/cancel", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		if d.cancel != nil {
			d.cancel()
		}
		d.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	own.HandleFunc("POST /api/desktop/close", func(w http.ResponseWriter, r *http.Request) {
		if err := d.shut(); err != nil {
			refuse(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	// These name a workspace, and answer with what the page needs next.
	type target struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	for path, act := range map[string]func(context.Context, target) (any, error){
		"create": func(_ context.Context, t target) (any, error) {
			created, err := d.library.Create(t.Name)
			if err != nil {
				return nil, err
			}
			return nil, d.enter(created.ID)
		},
		"rename": func(_ context.Context, t target) (any, error) {
			name, err := d.library.Rename(t.ID, t.Name)
			d.mu.Lock()
			defer d.mu.Unlock()
			if err == nil && d.id == t.ID {
				d.name = name
			}
			return nil, err
		},
		"enter": func(ctx context.Context, t target) (any, error) {
			if err := d.enter(t.ID); err != nil {
				return nil, err
			}
			return d.previews(ctx), nil
		},
		"free": func(_ context.Context, t target) (any, error) {
			freed, err := d.free(t.ID)
			return map[string]int64{"freed": freed}, err
		},
		"delete": func(_ context.Context, t target) (any, error) { return nil, d.remove(t.ID) },
	} {
		own.HandleFunc("POST /api/desktop/workspaces/"+path, func(w http.ResponseWriter, r *http.Request) {
			var request target
			if !read(w, r, &request) {
				return
			}
			answer, err := act(r.Context(), request)
			switch {
			case err != nil:
				refuse(w, err)
			case answer == nil:
				w.WriteHeader(http.StatusNoContent)
			default:
				reply(w, http.StatusOK, answer)
			}
		})
	}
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
			// Name is for a new workspace, when none is open.
			Name  string     `json:"name"`
			Files []openFile `json:"files"`
		}
		if !read(w, r, &request) {
			return
		}
		if refused := d.openChosen(r.Context(), request.Name, request.Files); refused != nil {
			reply(w, http.StatusUnprocessableEntity, refused)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	own.HandleFunc("POST /api/desktop/export", func(w http.ResponseWriter, r *http.Request) {
		var request exportRequest
		if !read(w, r, &request) {
			return
		}
		done, err := d.export(r.Context(), request)
		switch {
		case err != nil:
			refuse(w, err)
		case done == nil:
			w.WriteHeader(http.StatusNoContent)
		default:
			reply(w, http.StatusOK, done)
		}
	})
	own.HandleFunc("POST /api/desktop/export/cancel", func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		if d.cancelExport != nil {
			d.cancelExport()
		}
		d.mu.Unlock()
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
